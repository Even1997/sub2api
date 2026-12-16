// Package campaign owns invitation activities, separate from signup gates,
// affiliate rebates and lottery rewards.
package campaign

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	infra "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type Service struct{ DB *sql.DB }

type Tier struct {
	People int `json:"people"`
	Cards  int `json:"cards"`
}

type CardSpec struct {
	Model      string  `json:"model"`
	PayPercent int     `json:"pay_percent"`
	Hours      int     `json:"hours"`
	Days       int     `json:"days"`
	ValidFrom  string  `json:"valid_from,omitempty"`
	ValidTo    string  `json:"valid_to,omitempty"`
	Cap        float64 `json:"cap"` // zero means unlimited. Always wallet USD.
}

type Rules struct {
	CardSpec
	Name          string  `json:"name"`
	Start         string  `json:"start"`
	End           string  `json:"end"`
	Payment       float64 `json:"payment"` // settled CNY, net of refunds
	FirstRecharge bool    `json:"first_recharge,omitempty"`
	QQ            bool    `json:"qq"`
	Group         string  `json:"group"`
	Tiers         []Tier  `json:"tiers"`
}

type Activity struct {
	ID      int64 `json:"id"`
	Enabled bool  `json:"enabled"`
	Version int   `json:"version"`
	Rules   Rules `json:"rules"`
}

var modelID = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,127}$`)
var qqID = regexp.MustCompile(`^[1-9][0-9]{4,11}$`)

func invalid(reason string) error  { return infra.BadRequest("CAMPAIGN_INVALID", reason) }
func conflict(reason string) error { return infra.Conflict("CAMPAIGN_CONFLICT", reason) }
func dateOK(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil && s >= "2000-01-01" && s < "2200-01-01"
}
func amountOK(n float64) bool {
	return n >= 0 && n <= 100000 && math.Abs(n*100-math.Round(n*100)) < 1e-7
}
func (r *CardSpec) validateCard() error {
	r.Model = strings.ToLower(strings.TrimSpace(r.Model))
	if !modelID.MatchString(r.Model) || !amountOK(r.Cap) {
		return invalid("请检查计费模型 ID 和单卡减免上限")
	}
	if r.PayPercent < 1 || r.PayPercent > 99 || r.Hours < 1 || r.Hours > 8760 {
		return invalid("折扣需为 0.1 至 9.9 折，时长 1 至 8760 小时")
	}
	if r.Days == 0 {
		if !dateOK(r.ValidFrom) || !dateOK(r.ValidTo) || r.ValidFrom > r.ValidTo {
			return invalid("请检查卡片激活起止日期")
		}
	} else if r.Days < 1 || r.Days > 365 || r.ValidFrom != "" || r.ValidTo != "" {
		return invalid("领卡后 1 到 365 天内激活与固定日期只能二选一")
	}
	return nil
}

func (r *Rules) validate() error {
	if err := r.validateCard(); err != nil {
		return err
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Group = strings.TrimSpace(r.Group)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > 60 {
		return invalid("请填写活动名称，最多 60 字")
	}
	if !dateOK(r.Start) || !dateOK(r.End) || r.End < r.Start {
		return invalid("请检查活动起止日期")
	}
	if r.Days == 0 && r.ValidTo < r.End {
		return invalid("指定激活期限必须覆盖活动结束日")
	}
	if !amountOK(r.Payment) || r.Payment <= 0 {
		return invalid("请检查充值门槛和减免上限，金额最多两位小数")
	}
	if r.FirstRecharge {
		r.QQ = false
		r.Tiers = []Tier{}
		if r.Group != "" && !qqID.MatchString(r.Group) {
			return invalid("请填写正确的 QQ 群号或留空")
		}
		return nil
	}
	if r.QQ && !qqID.MatchString(r.Group) {
		return invalid("请填写正确的 QQ 群号")
	}
	if !r.QQ {
		r.Group = ""
	}
	if len(r.Tiers) < 1 || len(r.Tiers) > 8 {
		return invalid("需要 1 至 8 档奖励")
	}
	last := 0
	for _, v := range r.Tiers {
		if v.People <= last || v.People > 99999 || v.Cards < 1 || v.Cards > 100 {
			return invalid("人数须递增，每档奖励 1 到 100 张")
		}
		last = v.People
	}
	return nil
}

func (s *Service) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); errors.Is(err, sql.ErrNoRows) {
		return conflict("记录不存在或状态已变化，请刷新后重试")
	} else if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) Save(ctx context.Context, a Activity) (int64, error) {
	if err := a.Rules.validate(); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(a.Rules)
	if err != nil {
		return 0, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if a.ID == 0 {
			return tx.QueryRowContext(ctx, `INSERT INTO model_campaigns(rules,enabled) VALUES($1,$2) RETURNING id`, string(raw), a.Enabled).Scan(&a.ID)
		}
		var changed bool
		if err := tx.QueryRowContext(ctx, `SELECT rules<>$3::jsonb FROM model_campaigns WHERE id=$1 AND version=$2 FOR UPDATE`, a.ID, a.Version, string(raw)).Scan(&changed); err != nil {
			return err
		}
		if changed {
			var locked bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM campaign_members WHERE campaign_id=$1)`, a.ID).Scan(&locked); err != nil {
				return err
			}
			if locked {
				return conflict("活动已有用户参与，请复制为新活动后修改规则")
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE model_campaigns SET enabled=$2,rules=$3,version=version+1 WHERE id=$1`, a.ID, a.Enabled, string(raw))
		return err
	})
	return a.ID, err
}

const openPeriod = `enabled AND (now() AT TIME ZONE 'Asia/Shanghai')::date
 BETWEEN (rules->>'start')::date AND (rules->>'end')::date`

func openCampaign(ctx context.Context, tx *sql.Tx, id int64) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT `+openPeriod+` FROM model_campaigns WHERE id=$1 FOR SHARE`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return conflict("活动未开始、已暂停或已结束")
	}
	return nil
}

func (s *Service) Code(ctx context.Context, uid, cid int64) (string, error) {
	var code string
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := openCampaign(ctx, tx, cid); err != nil {
			return err
		}
		return ensureCode(ctx, tx, uid, cid, &code)
	})
	return code, err
}

func ensureCode(ctx context.Context, tx *sql.Tx, uid, cid int64, code *string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO campaign_codes(campaign_id,owner_id,code) VALUES($1,$2,$3)
 ON CONFLICT(campaign_id,owner_id) DO NOTHING`, cid, uid, "AC-"+strings.ToUpper(rand.Text()[:10])); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, "SELECT code FROM campaign_codes WHERE campaign_id=$1 AND owner_id=$2", cid, uid).Scan(code)
}

type signupInvite struct {
	service *Service
	code    string
}

var inviteCode = regexp.MustCompile(`^AC-[A-Z2-7]{10}$`)

func (s *Service) WithSignupInvite(ctx context.Context, code string) context.Context {
	if code != "" && !inviteCode.MatchString(code) {
		return ctx
	}
	return context.WithValue(ctx, signupInvite{}, signupInvite{s, code})
}

// Only called after a new account commits, never when an existing user signs in.
// An expired or invalid invitation must not interrupt registration.
func BindSignup(ctx context.Context, uid int64) {
	invite, ok := ctx.Value(signupInvite{}).(signupInvite)
	if !ok {
		return
	}
	if err := invite.service.bind(ctx, uid, 0, invite.code, true); err != nil && infra.Code(err) >= 500 {
		slog.ErrorContext(ctx, "campaign signup binding failed", "user_id", uid, "error", err)
	}
}

func (s *Service) Bind(ctx context.Context, uid, cid int64, code string) error {
	return s.bind(ctx, uid, cid, code, false)
}

func (s *Service) bind(ctx context.Context, uid, cid int64, code string, signup bool) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	return s.write(ctx, func(tx *sql.Tx) error {
		if signup && code == "" {
			// An explicit campaign link takes precedence over a stored referral.
			var inviter int64
			err := tx.QueryRowContext(ctx, `SELECT a.id,f.inviter_id FROM user_affiliates f
 JOIN users i ON i.id=f.inviter_id CROSS JOIN model_campaigns a
 WHERE f.user_id=$1 AND i.deleted_at IS NULL AND i.status='active'
 AND (a.rules->>'first_recharge')::boolean AND `+openPeriod+`
 ORDER BY a.id DESC LIMIT 1 FOR SHARE OF a`, uid).Scan(&cid, &inviter)
			if err != nil {
				return err
			}
			if err := ensureCode(ctx, tx, inviter, cid, &code); err != nil {
				return err
			}
		} else if signup {
			if err := tx.QueryRowContext(ctx, "SELECT campaign_id FROM campaign_codes WHERE code=$1", code).Scan(&cid); err != nil {
				return err
			}
		}
		if err := openCampaign(ctx, tx, cid); err != nil {
			return err
		}
		// A single account can race two different campaign IDs. Acquire the
		// lock in a separate statement so the check sees the first commit.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(48220,hashint8($1))`, uid); err != nil {
			return err
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM campaign_members m JOIN model_campaigns a ON a.id=m.campaign_id
 WHERE m.user_id=$1 AND (a.rules->>'end')::date >= (now() AT TIME ZONE 'Asia/Shanghai')::date
)`, uid).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return conflict("已有未结束的邀请活动，不能重复绑定或换绑")
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO campaign_members(campaign_id,user_id,code)
 SELECT a.id,u.id,c.code FROM model_campaigns a JOIN campaign_codes c ON c.campaign_id=a.id
 JOIN users u ON u.id=$2 WHERE a.id=$1 AND c.code=$3 AND c.owner_id<>u.id
 AND coalesce((a.rules->>'first_recharge')::boolean,false)=$4
 AND u.created_at >= ((a.rules->>'start')::date::timestamp AT TIME ZONE 'Asia/Shanghai')
 AND NOT EXISTS(SELECT 1 FROM payment_orders WHERE user_id=u.id AND order_type='balance' AND paid_at IS NOT NULL)
 ON CONFLICT DO NOTHING`, cid, uid, code, signup)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return invalid("请使用他人的本期活动码，仅限活动期内注册且未充值的新用户")
		}
		return nil
	})
}

func (s *Service) Submit(ctx context.Context, uid, cid int64, qq string) error {
	if !qqID.MatchString(qq) {
		return invalid("QQ 号格式无效")
	}
	digest := sha256.Sum256([]byte(qq))
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := openCampaign(ctx, tx, cid); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE campaign_members m SET qq_hash=$3,qq_mask=$4,pin=$5,review='pending',reason=NULL,reviewed_by=NULL,reviewed_at=NULL
 FROM model_campaigns c WHERE m.campaign_id=c.id AND m.user_id=$1 AND c.id=$2
 AND m.review IN ('none','rejected') AND (c.rules->>'qq')::boolean AND m.paid>=(c.rules->>'payment')::numeric`,
			uid, cid, hex.EncodeToString(digest[:]), qq[:1]+"***"+qq[len(qq)-2:], strings.ToUpper(rand.Text()[:8]))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return conflict("请先绑定活动码并达到实付门槛，不要重复提交")
		}
		return nil
	})
}

type Review struct {
	Approve bool   `json:"approve"`
	Pin     string `json:"pin"`
	QQ      string `json:"qq"`
	Reason  string `json:"reason"`
}

func (s *Service) Review(ctx context.Context, actor, id int64, in Review) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var code, pin, hash string
		var paid, duplicate, canIssue bool
		// Lock the applicant before deciding. The partial unique index is the
		// final guard for simultaneous approvals under different inviters.
		err := tx.QueryRowContext(ctx, `SELECT m.code,m.pin,m.qq_hash,m.paid >= (a.rules->>'payment')::numeric,
 a.enabled AND coalesce((a.rules->>'valid_to')::date>=(now() AT TIME ZONE 'Asia/Shanghai')::date,true),
 EXISTS(SELECT 1 FROM campaign_members v WHERE v.campaign_id=m.campaign_id AND v.review='approved' AND v.qq_hash=m.qq_hash)
 FROM campaign_members m JOIN model_campaigns a ON m.campaign_id=a.id WHERE m.id=$1 AND m.review='pending' AND (a.rules->>'qq')::boolean
 FOR UPDATE OF m FOR SHARE OF a`, id).Scan(&code, &pin, &hash, &paid, &canIssue, &duplicate)
		if err != nil {
			return err
		}
		reason := strings.TrimSpace(in.Reason)
		status := "rejected"
		if in.Approve {
			if !canIssue {
				return conflict("活动已停用或激活期限已过，无法通过核验")
			}
			digest := sha256.Sum256([]byte(strings.TrimSpace(in.QQ)))
			if duplicate {
				return conflict("该 QQ 号已参加本次活动")
			}
			if !paid {
				return conflict("退款后实付未达标")
			}
			if !strings.EqualFold(pin, strings.TrimSpace(in.Pin)) || hash != hex.EncodeToString(digest[:]) {
				return invalid("QQ 号或核验码不匹配")
			}
			status, reason = "approved", ""
		} else if reason == "" || utf8.RuneCountInString(reason) > 120 {
			return invalid("请填写退回原因，最多 120 字")
		}
		_, err = tx.ExecContext(ctx, `UPDATE campaign_members SET review=$2,pin=NULL,qualified=$3,reviewed_by=$4,reviewed_at=now(),reason=$5 WHERE id=$1`, id, status, in.Approve, actor, reason)
		if err != nil {
			var pg interface{ SQLState() string }
			if errors.As(err, &pg) && pg.SQLState() == "23505" {
				return conflict("该 QQ 号已参加本次活动")
			}
			return err
		}
		if in.Approve {
			_, err = tx.ExecContext(ctx, "SELECT campaign_reconcile($1)", code)
		}
		return err
	})
}

type Grant struct {
	Card    *CardSpec `json:"card,omitempty"`
	UserID  int64     `json:"user_id"`
	Version int       `json:"version"`
	Count   int       `json:"count"`
	Note    string    `json:"note"`
}

func (s *Service) Grant(ctx context.Context, actor, cid int64, key string, g Grant) error {
	if actor <= 0 || cid < 0 || (cid == 0) != (g.Card != nil) {
		return invalid("请选择要发放的卡片")
	}
	var spec any
	if g.Card != nil {
		if err := g.Card.validateCard(); err != nil {
			return err
		}
		data, err := json.Marshal(g.Card)
		if err != nil {
			return err
		}
		spec = string(data)
	}
	key = strings.TrimSpace(key)
	g.Note = strings.TrimSpace(g.Note)
	if len(key) < 8 || len(key) > 120 || g.Count < 1 || g.Count > 5 || g.UserID <= 0 || g.Note == "" || utf8.RuneCountInString(g.Note) > 100 {
		return invalid("请检查收卡用户、张数、发卡原因与请求标识")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,81837))`, key); err != nil {
			return err
		}
		var n int
		var same bool
		if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(bool_and(
 coalesce(campaign_id,0)=$3 AND user_id=$4 AND note=$5 AND manual_spec IS NOT DISTINCT FROM $6::jsonb),false)
 FROM model_cards WHERE issuer_id=$1 AND issue_key=$2`, actor, key, cid, g.UserID, g.Note, spec).Scan(&n, &same); err != nil {
			return err
		}
		if n > 0 {
			if same && n == g.Count {
				return nil
			}
			return conflict("发卡请求标识已被使用")
		}
		var u int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL FOR SHARE`, g.UserID).Scan(&u); err != nil {
			return err
		}
		if g.Card != nil {
			res, err := tx.ExecContext(ctx, `INSERT INTO model_cards(user_id,ordinal,issuer_id,issue_key,note,manual_spec,
 model,pay_percent,hours,cap,valid_from,valid_until)
 SELECT $1,i,$2,$3,$4,r,r->>'model',(r->>'pay_percent')::int,(r->>'hours')::int,nullif((r->>'cap')::numeric,0),
 greatest(now(),(r->>'valid_from')::date::timestamp AT TIME ZONE 'Asia/Shanghai'),
 coalesce(((r->>'valid_to')::date+1)::timestamp AT TIME ZONE 'Asia/Shanghai',now()+(r->>'days')::int*interval '24 hours')
 FROM (SELECT $5::jsonb AS r) spec CROSS JOIN generate_series(1,$6::int) i
 WHERE coalesce((r->>'valid_to')::date >= (now() AT TIME ZONE 'Asia/Shanghai')::date,true)`, g.UserID, actor, key, g.Note, spec, g.Count)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != int64(g.Count) {
				return invalid("卡片的激活期限已过，请重新选择日期")
			}
			return nil
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT coalesce((rules->>'valid_to')::date>=(now() AT TIME ZONE 'Asia/Shanghai')::date,true)
 FROM model_campaigns WHERE id=$1 AND version=$2 FOR SHARE`, cid, g.Version).Scan(&active); err != nil {
			return err
		}
		if !active {
			return invalid("该模板的激活期限已过")
		}
		_, err := tx.ExecContext(ctx, `SELECT campaign_issue($1,$2,$3,NULL,NULL,$4,$5,$6)`, cid, g.UserID, g.Count, actor, key, g.Note)
		return err
	})
}

func (s *Service) Activate(ctx context.Context, uid, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// Serialise across all keys and browser sessions of the same user.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(48219,hashint8($1))`, uid); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE model_cards c SET activated_at=now(),ends_at=now()+hours*interval '1 hour'
 WHERE id=$1 AND user_id=$2 AND NOT revoked AND activated_at IS NULL AND now()>=valid_from AND now()<valid_until
 AND NOT EXISTS(SELECT 1 FROM model_cards x WHERE x.user_id=c.user_id AND x.model=c.model
 AND x.spend_id IS NULL AND x.ends_at>now() AND (x.cap IS NULL OR x.used<x.cap))`, id, uid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return conflict("不在激活期内、卡已失效或同模型仍有卡计时中")
		}
		return nil
	})
}
