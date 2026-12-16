//go:build integration

package campaign_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/campaign"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCampaignLifecycle(t *testing.T) {
	dsn := os.Getenv("CAMPAIGN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires dedicated CAMPAIGN_TEST_DSN")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()
	var dbname string
	require.NoError(t, db.QueryRow("SELECT current_database()").Scan(&dbname))
	require.True(t, strings.HasSuffix(dbname, "_campaign_test"))
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	svc := campaign.Service{DB: db}
	id := func(query string, args ...any) int64 {
		var n int64
		require.NoError(t, db.QueryRow(query, args...).Scan(&n))
		return n
	}
	create := func() int64 {
		return id("INSERT INTO users(email,password_hash,balance) VALUES($1,'-',100) RETURNING id", "ca-"+rand.Text()+"@test.invalid")
	}
	owner := create()
	t.Run("direct issue without a campaign", func(t *testing.T) {
		recipient := create()
		spec := campaign.CardSpec{Model: "test-direct", PayPercent: 65, Hours: 12, Days: 7, Cap: 2}
		g := campaign.Grant{Card: &spec, UserID: recipient, Count: 2, Note: "独立发卡"}
		for range 2 {
			require.NoError(t, svc.Grant(ctx, owner, 0, "direct-test", g))
		}
		require.Equal(t, int64(2), id("SELECT count(*) FROM model_cards WHERE user_id=$1 AND campaign_id IS NULL AND code IS NULL AND pay_percent=65 AND valid_until=issued_at+interval '168 hours'", recipient))
		card := id("SELECT min(id) FROM model_cards WHERE user_id=$1", recipient)
		require.NoError(t, svc.Activate(ctx, recipient, card))
		require.Equal(t, int64(1), id("SELECT count(*) FROM model_cards WHERE id=$1 AND ends_at=activated_at+interval '12 hours'", card))
		spec.PayPercent = 50
		require.Error(t, svc.Grant(ctx, owner, 0, "direct-test", g))
		spec.PayPercent = 0
		require.Error(t, svc.Grant(ctx, owner, 0, "bad-price", g))
		spec = campaign.CardSpec{Model: "test-direct", PayPercent: 50, Hours: 12, ValidFrom: "2020-01-01", ValidTo: "2020-02-01"}
		require.Error(t, svc.Grant(ctx, owner, 0, "past-window", g))
		g.Card = nil
		require.Error(t, svc.Grant(ctx, owner, 0, "missing-spec", g))
		require.Equal(t, int64(2), id("SELECT count(*) FROM model_cards WHERE user_id=$1", recipient))
	})
	act := campaign.Activity{Enabled: true, Rules: campaign.Rules{Name: "Astra", CardSpec: campaign.CardSpec{Model: "gpt-6.3-astra", PayPercent: 50, Hours: 24, Days: 30, Cap: 5}, Payment: 60, QQ: true, Group: "1234567", Start: "2020-01-01", End: "2099-12-31", Tiers: []campaign.Tier{{People: 1, Cards: 1}, {People: 5, Cards: 3}}}}
	cid, err := svc.Save(ctx, act)
	require.NoError(t, err)
	code, err := svc.Code(ctx, owner, cid)
	require.NoError(t, err)
	report, err := svc.Admin(ctx, campaign.AdminQuery{ID: cid, View: "codes"})
	require.NoError(t, err)
	require.Contains(t, string(report), code, "a code with no signups is still tracked")
	require.Error(t, svc.Bind(ctx, owner, cid, code))
	var last int64
	order := func(uid int64, amount int) int64 {
		return id(`INSERT INTO payment_orders(user_id,amount,pay_amount,status,order_type,expires_at,paid_at,completed_at,out_trade_no)
 VALUES($1,100,$2,'COMPLETED','balance',now(),now(),now(),$3) RETURNING id`, uid, amount, rand.Text())
	}
	t.Run("signup link and one card per first recharge", func(t *testing.T) {
		a := campaign.Activity{Enabled: true, Rules: act.Rules}
		a.Rules.FirstRecharge, a.Rules.Payment = true, 5
		a.Rules.QQ = true // Stale editor fields must not re-enable reviews.
		event, err := svc.Save(ctx, a)
		require.NoError(t, err)
		link, err := svc.Code(ctx, owner, event)
		require.NoError(t, err)
		require.Error(t, svc.Bind(ctx, create(), event, link), "existing users cannot manually join")
		signup := svc.WithSignupInvite(ctx, link)
		campaign.BindSignup(signup, owner)
		count := func() int64 { return id("SELECT count(*) FROM campaign_members WHERE campaign_id=$1", event) }
		require.Zero(t, count())

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		settings := repository.NewSettingRepository(client)
		require.NoError(t, settings.Set(ctx, service.SettingKeyRegistrationEnabled, "true"))
		cfg := &config.Config{}
		cfg.JWT.Secret = strings.Repeat("t", 32)
		require.NoError(t, settings.Set(ctx, service.SettingKeyAffiliateEnabled, "true"))
		ss := service.NewSettingService(settings, cfg)
		aff := service.NewAffiliateService(repository.NewAffiliateRepository(client, db), ss, nil, nil)
		auth := service.NewAuthService(client, repository.NewUserRepository(client, db), nil, nil, cfg, ss, nil, nil, nil, nil, nil, aff, nil)
		register := func(c context.Context) *service.User {
			_, user, err := auth.Register(c, "first"+rand.Text()+"@example.com", "test-only-password")
			require.NoError(t, err)
			return user
		}
		old := register(svc.WithSignupInvite(ctx, "AC-AAAAAAAAAA"))
		_, _, err = auth.Login(signup, old.Email, "test-only-password")
		require.NoError(t, err)
		require.Zero(t, count(), "invalid link and ordinary login")
		u := register(signup).ID
		campaign.BindSignup(signup, u)
		require.Equal(t, int64(1), count())
		order(u, 4)
		order(u, 50)
		require.Equal(t, int64(1), id("SELECT count(*) FROM campaign_members WHERE user_id=$1 AND paid=4.00 AND NOT qualified", u))
		activeCards := func() int64 { return id("SELECT count(*) FROM model_cards WHERE code=$1 AND NOT revoked", link) }
		require.Zero(t, activeCards())
		first, second := create(), create()
		campaign.BindSignup(signup, first)
		campaign.BindSignup(signup, second)
		oid := order(first, 5)
		order(second, 20)
		order(first, 50)
		_, err = db.Exec("UPDATE payment_orders SET status='COMPLETED' WHERE id=$1", oid)
		require.NoError(t, err)
		require.Equal(t, int64(2), activeCards())
		require.Error(t, svc.Submit(ctx, first, event, "1234567"))
		_, err = db.Exec("UPDATE payment_orders SET status='PARTIALLY_REFUNDED',refund_amount=1 WHERE id=$1", oid)
		require.NoError(t, err)
		require.Equal(t, int64(1), activeCards())
		require.Equal(t, second, id("SELECT m.user_id FROM model_cards c JOIN campaign_members m ON m.id=c.invite_member_id WHERE c.code=$1 AND NOT revoked", link))
		_, err = db.Exec("UPDATE payment_orders SET status='REFUNDED',refund_amount=amount WHERE id=$1", oid)
		require.NoError(t, err)
		order(first, 20)
		require.Equal(t, int64(2), id("SELECT count(*) FROM model_cards WHERE code=$1", link))
		require.Equal(t, int64(1), activeCards())
		referrer := create()
		profile, err := aff.EnsureUserAffiliate(ctx, referrer)
		require.NoError(t, err)
		referred := func(c context.Context, affCode string) int64 {
			_, user, err := auth.RegisterWithVerification(c, "aff"+rand.Text()+"@example.com", "test-only-password", "", "", "", affCode)
			require.NoError(t, err)
			return user.ID
		}
		httpCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		httpCtx.Request = httptest.NewRequest("POST", "/api/v1/auth/register", nil)
		handler.NewCampaignHandler(db).SignupInvite(httpCtx)
		plain := httpCtx.Request.Context()
		referred(plain, "invalid!")
		require.Equal(t, int64(3), count())
		viaAff := referred(plain, profile.AffCode)
		require.Equal(t, int64(4), count(), "affiliate registration must bind before first payment")
		campaign.BindSignup(plain, viaAff)
		require.Equal(t, referrer, id("SELECT inviter_id FROM user_affiliates WHERE user_id=$1", viaAff))
		require.Equal(t, int64(4), count())
		affOrder := order(viaAff, 5)
		order(viaAff, 10)
		require.Equal(t, int64(1), id("SELECT count(*) FROM model_cards WHERE user_id=$1 AND campaign_id=$2 AND NOT revoked", referrer, event))
		_, err = db.Exec("UPDATE payment_orders SET status='REFUNDED',refund_amount=amount WHERE id=$1", affOrder)
		require.NoError(t, err)
		require.Equal(t, int64(1), id("SELECT count(*) FROM model_cards WHERE user_id=$1 AND campaign_id=$2 AND revoked", referrer, event))
		both := referred(signup, profile.AffCode)
		require.Equal(t, referrer, id("SELECT inviter_id FROM user_affiliates WHERE user_id=$1", both))
		require.Equal(t, owner, id("SELECT c.owner_id FROM campaign_members m JOIN campaign_codes c USING(code) WHERE m.user_id=$1", both))
		require.Equal(t, int64(2), id("SELECT aff_count FROM user_affiliates WHERE user_id=$1", referrer))
		paused := create()
		campaign.BindSignup(signup, paused)
		a.ID, a.Version, a.Enabled = event, 1, false
		_, err = svc.Save(ctx, a)
		require.NoError(t, err)
		order(paused, 20)
		campaign.BindSignup(signup, create())
		referred(plain, profile.AffCode)
		require.Equal(t, int64(6), count())
		a.Version, a.Enabled = 2, true
		_, err = svc.Save(ctx, a)
		require.NoError(t, err)
		order(paused, 20)
		require.Equal(t, int64(1), activeCards())

		latest, err := svc.Save(ctx, campaign.Activity{Enabled: true, Rules: a.Rules})
		require.NoError(t, err)
		fresh := referred(plain, profile.AffCode)
		require.Equal(t, latest, id("SELECT campaign_id FROM campaign_members WHERE user_id=$1", fresh))
		require.Equal(t, int64(6), count())
	})

	for i := 1; i <= 6; i++ {
		u := create()
		require.NoError(t, svc.Bind(ctx, u, cid, code))
		require.Error(t, svc.Bind(ctx, u, cid, code))
		order(u, 20)
		require.Error(t, svc.Submit(ctx, u, cid, "123456"))
		oid := order(u, 40)
		if i == 1 {
			// Paid but no QQ submitted: searchable by UID, not yet actionable.
			var result struct {
				Pending, Total int
				Members        []struct {
					ID     int64
					UserID int64 `json:"user_id"`
					Review string
				}
			}
			query := campaign.AdminQuery{ID: cid, View: "review"}
			queue, err := svc.Admin(ctx, query)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(queue, &result))
			require.Empty(t, result.Members)
			query.Search = fmt.Sprint(u)
			found, err := svc.Admin(ctx, query)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(found, &result))
			require.Zero(t, result.Pending)
			require.Equal(t, 1, result.Total)
			require.Len(t, result.Members, 1)
			require.Equal(t, u, result.Members[0].UserID)
			require.Equal(t, "none", result.Members[0].Review)
			require.Error(t, svc.Review(ctx, owner, result.Members[0].ID, campaign.Review{Reason: "未在群内"}))
		}
		if i == 5 {
			last = oid
		}
		qq := fmt.Sprint(100000 + i)
		if i == 6 {
			qq = "100001"
		}
		require.NoError(t, svc.Submit(ctx, u, cid, qq))
		var pin string
		var member int64
		require.NoError(t, db.QueryRow("SELECT id,pin FROM campaign_members WHERE user_id=$1", u).Scan(&member, &pin))
		admin, err := svc.Admin(ctx, campaign.AdminQuery{ID: cid, View: "review"})
		require.NoError(t, err)
		require.NotContains(t, string(admin), pin)
		require.NotContains(t, string(admin), "qq_hash")
		require.Contains(t, string(admin), `"review": "pending"`)
		user, err := svc.User(ctx, u)
		require.NoError(t, err)
		require.Contains(t, string(user), pin)
		input := campaign.Review{Approve: true, Pin: pin, QQ: qq}
		require.Error(t, svc.Review(ctx, owner, member, campaign.Review{Approve: true, QQ: qq, Pin: "bad"}))
		if i == 1 {
			require.NoError(t, svc.Review(ctx, owner, member, campaign.Review{Reason: "未在群内"}))
			require.NoError(t, svc.Submit(ctx, u, cid, qq))
			require.Error(t, svc.Review(ctx, owner, member, input))
			require.NoError(t, db.QueryRow("SELECT pin FROM campaign_members WHERE id=$1", member).Scan(&input.Pin))
		}
		if i == 6 {
			require.Error(t, svc.Review(ctx, owner, member, input))
			break
		}
		require.NoError(t, svc.Review(ctx, owner, member, input))
		require.Error(t, svc.Review(ctx, owner, member, input))
		want := int64(1)
		if i == 5 {
			want = 4
		}
		require.Equal(t, want, id("SELECT count(*) FROM model_cards WHERE code=$1", code))
	}
	_, err = db.Exec("UPDATE payment_orders SET status='REFUNDED',refund_amount=amount WHERE id=$1", last)
	require.NoError(t, err)
	require.Equal(t, int64(3), id("SELECT count(*) FROM model_cards WHERE code=$1 AND revoked", code))
	grant := campaign.Grant{UserID: owner, Count: 2, Version: 1, Note: "补偿"}
	for range 2 {
		require.NoError(t, svc.Grant(ctx, owner, cid, "test-manual", grant))
	}
	require.Equal(t, int64(2), id("SELECT count(*) FROM model_cards WHERE campaign_id=$1 AND code IS NULL", cid))
	// Manual issuance and invitation totals must not mix. Pricing and review
	// data are fetched separately so filtering never changes the totals.
	var stats struct {
		Manual int `json:"manual_total"`
		Codes  []struct{ Bound, Qualified, Issued int }
	}
	summary, err := svc.Admin(ctx, campaign.AdminQuery{ID: cid, View: "codes", Search: strings.ToLower(code)})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(summary, &stats))
	require.Len(t, stats.Codes, 1)
	require.Equal(t, 6, stats.Codes[0].Bound)
	require.Equal(t, 4, stats.Codes[0].Qualified)
	require.Equal(t, 1, stats.Codes[0].Issued)
	require.Equal(t, 2, stats.Manual)
	history, err := svc.Admin(ctx, campaign.AdminQuery{ID: cid, View: "manual"})
	require.NoError(t, err)
	require.NotContains(t, string(history), "test-manual")
	require.Contains(t, string(history), grant.Note)
	first := id("SELECT min(id) FROM model_cards WHERE code=$1", code)
	require.NoError(t, svc.Activate(ctx, owner, first))
	require.Error(t, svc.Activate(ctx, owner, id("SELECT max(id) FROM model_cards WHERE campaign_id=$1", cid)))
	key := id("INSERT INTO api_keys(user_id,key,name) VALUES($1,$2,'test') RETURNING id", owner, "ca-"+code)
	acc := id("INSERT INTO accounts(name,type,platform) VALUES('test','oauth','openai') RETURNING id")
	repo := repository.NewUsageBillingRepository(nil, db)
	bill := func(req, model string) error {
		cmd := service.UsageBillingCommand{RequestID: req, APIKeyID: key, UserID: owner, AccountID: acc, AccountType: "oauth", Model: model, CardModel: model, CardTokenCost: 4, BalanceCost: 6, APIKeyQuotaCost: 6}
		_, err := repo.Apply(ctx, &cmd)
		return err
	}
	require.NoError(t, bill("other", "gpt-6-astra"))
	check := func(query string, key int64, want float64) {
		t.Helper()
		var value float64
		require.NoError(t, db.QueryRow(query, key).Scan(&value))
		require.Equal(t, want, value)
	}
	check("SELECT balance FROM users WHERE id=$1", owner, 94)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- bill(fmt.Sprint("dup", i%4), act.Rules.Model) }()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	check("SELECT used FROM model_cards WHERE id=$1", first, 5)
	check("SELECT balance FROM users WHERE id=$1", owner, 75)
	check("SELECT quota_used FROM api_keys WHERE id=$1", key, 25)

	// A durable retry must preserve both the non-token surcharge and the
	// original quote. The canonical usage log and customer limits agree.
	second := id("SELECT max(id) FROM model_cards WHERE campaign_id=$1", cid)
	require.Error(t, svc.Activate(ctx, create(), second))
	require.NoError(t, svc.Activate(ctx, owner, second))
	durable := repo.(service.DurableUsageBillingRepository)
	cmd := service.UsageBillingCommand{RequestID: "staged", APIKeyID: key, UserID: owner, AccountID: acc, AccountType: "oauth", Model: act.Rules.Model, CardModel: act.Rules.Model, CardTokenCost: 4, BalanceCost: 6, APIKeyQuotaCost: 6}
	usage := service.UsageLog{RequestID: cmd.RequestID, UserID: owner, APIKeyID: key, AccountID: acc, Model: cmd.Model, InputTokens: 10, ActualCost: 6, TotalCost: 6, CreatedAt: time.Now().UTC()}
	usage.RateMultiplier = 1
	for i := 0; i < 2; i++ {
		require.NoError(t, durable.StageUsageBilling(ctx, &cmd, &usage))
		r, err := durable.ApplyStagedUsageBilling(ctx, service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: key})
		require.NoError(t, err)
		require.Equal(t, i == 0, r.Result.Applied)
		require.Equal(t, 2.0, r.Result.CardSaved)
	}
	check("SELECT actual_cost FROM usage_logs WHERE api_key_id=$1 AND request_id='staged'", key, 4)
	check("SELECT total_cost FROM usage_logs WHERE api_key_id=$1 AND request_id='staged'", key, 6)
	check("SELECT used FROM model_cards WHERE id=$1", second, 2)
	check("SELECT balance FROM users WHERE id=$1", owner, 71)
	check("SELECT quota_used FROM api_keys WHERE id=$1", key, 29)
	logs := repository.NewUsageLogRepository(nil, db)
	detail, err := logs.GetByID(ctx, id("SELECT id FROM usage_logs WHERE request_id='staged' AND api_key_id=$1", key))
	require.NoError(t, err)
	require.Equal(t, &service.ModelCardDiscount{PayPercent: 50, Saved: 2}, detail.ModelCardDiscount)
	historyRows, _, err := logs.ListByAPIKeyAndTimeRange(ctx, key, usage.CreatedAt.Add(-time.Minute), usage.CreatedAt.Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, historyRows, 1)
	require.Equal(t, detail.ModelCardDiscount, historyRows[0].ModelCardDiscount)

	// Automatic qualification: paused orders never leak into a later sum.
	act.Rules.QQ = false
	cid, err = svc.Save(ctx, act)
	require.NoError(t, err)
	code, err = svc.Code(ctx, owner, cid)
	require.NoError(t, err)
	u := create()
	require.NoError(t, svc.Bind(ctx, u, cid, code))
	act.ID, act.Version, act.Enabled = cid, 1, false
	_, err = svc.Save(ctx, act)
	require.NoError(t, err)
	order(u, 80)
	act.Version, act.Enabled = 2, true
	_, err = svc.Save(ctx, act)
	require.NoError(t, err)
	order(u, 20)
	check("SELECT paid FROM campaign_members WHERE user_id=$1", u, 20)
	oid := order(u, 40)
	card := id("SELECT id FROM model_cards WHERE code=$1 AND NOT revoked", code)
	_, err = db.Exec("UPDATE payment_orders SET status='PARTIALLY_REFUNDED',refund_amount=25 WHERE id=$1", oid)
	require.NoError(t, err)
	check("SELECT paid FROM campaign_members WHERE user_id=$1", u, 50)
	require.Equal(t, int64(1), id("SELECT count(*) FROM model_cards WHERE id=$1 AND revoked", card))
	order(u, 10)
	require.Equal(t, card, id("SELECT id FROM model_cards WHERE code=$1 AND NOT revoked", code))
	require.Equal(t, int64(1), id("SELECT count(*) FROM model_cards WHERE code=$1", code))

	// Make two active campaigns compete for the same new user.
	// A single settlement must not unlock two invitation rewards.
	act.ID, act.Version = 0, 0
	other, err := svc.Save(ctx, act)
	require.NoError(t, err)
	otherCode, err := svc.Code(ctx, owner, other)
	require.NoError(t, err)
	newUser := create()
	competing := make(chan error, 2)
	start := make(chan struct{})
	for event, invitation := range map[int64]string{cid: code, other: otherCode} {
		go func() {
			<-start
			competing <- svc.Bind(ctx, newUser, event, invitation)
		}()
	}
	close(start)
	firstBind, secondBind := <-competing, <-competing
	require.True(t, (firstBind == nil) != (secondBind == nil), "expected one accepted binding, got %v and %v", firstBind, secondBind)
	receipt := order(newUser, 60)
	require.Equal(t, int64(1), id("SELECT count(*) FROM campaign_payments WHERE order_id=$1", receipt))

	// A fixed activation window is independent of the duration after activation.
	act.ID, act.Version = 0, 0
	act.Rules.Model = "test-future-model"
	act.Rules.Days, act.Rules.ValidFrom, act.Rules.ValidTo = 0, "2099-12-01", "2099-12-30"
	_, err = svc.Save(ctx, act)
	require.Error(t, err, "activation cannot end before the campaign")
	act.Rules.ValidTo = act.Rules.End
	cid, err = svc.Save(ctx, act)
	require.NoError(t, err)
	require.NoError(t, svc.Grant(ctx, owner, cid, "future-window", grant))
	require.Error(t, svc.Activate(ctx, owner, id("SELECT min(id) FROM model_cards WHERE campaign_id=$1", cid)))
}
