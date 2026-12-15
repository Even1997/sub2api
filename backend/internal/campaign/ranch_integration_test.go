//go:build integration

package campaign_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/campaign"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestRanchExchange(t *testing.T) {
	dsn := os.Getenv("RANCH_TEST_DSN")
	if dsn == "" {
		t.Skip("requires a disposable *_ranch_test database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	var name string
	require.NoError(t, db.QueryRow("SELECT current_database()").Scan(&name))
	require.True(t, strings.HasSuffix(name, "_ranch_test"))
	ctx := context.Background()
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	s := campaign.Service{DB: db}
	id := func() int64 {
		var uid int64
		require.NoError(t, db.QueryRow("INSERT INTO users(email,password_hash) VALUES($1,'-') RETURNING id", rand.Text()+"@test.invalid").Scan(&uid))
		return uid
	}
	admin, uid, other := id(), id(), id()
	run := func(q string, args ...any) { _, e := db.Exec(q, args...); require.NoError(t, e) }
	run("UPDATE ranch_shop SET public_access=false,reserved_cents=0")
	_, err = s.Ranch(ctx, uid, false, nil)
	require.Error(t, err)
	_, err = s.Ranch(ctx, admin, true, nil)
	require.NoError(t, err)
	c, err := s.RanchAdmin(ctx, admin, nil)
	require.NoError(t, err)
	c.Public = true
	c.Rules.Exchange = true
	c.Goods[0].Stock = 5
	c.Goods[0].Price = 10
	c.Goods[0].Limit = 1
	c.Budget = 30
	if len(c.Goods) == 4 {
		c.Goods = append(c.Goods, c.Goods[0])
	}
	c.Goods[4] = c.Goods[0]
	c.Goods[4].Model = "other-model"
	c.Goods[4].Limit = 0
	c, err = s.RanchAdmin(ctx, admin, &c.RanchShop)
	require.NoError(t, err)
	act := func(u int64, a string, i int, v int64) (campaign.RanchView, error) {
		return s.Ranch(ctx, u, false, &campaign.RanchAction{Action: a, Index: i, Version: v, ShopVersion: c.Version})
	}
	for _, u := range []int64{uid, other} {
		_, err = act(u, "day", 0, 0)
		require.Error(t, err)
		_, err = act(u, "gather", 0, 0)
		require.NoError(t, err)
		_, err = act(u, "meal", 0, 1)
		require.NoError(t, err)
	}
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range 12 {
		wg.Go(func() {
			if _, e := act(uid, "pay", 0, 2); e == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())
	v, err := s.Ranch(ctx, uid, false, nil)
	require.NoError(t, err)
	require.Equal(t, 40, v.State.Pts)
	require.Equal(t, 4, v.Goods[0].Stock)
	_, err = act(uid, "pay", 0, 3)
	require.Error(t, err)
	_, err = act(uid, "pay", 4, 3)
	require.NoError(t, err)
	_, err = act(uid, "pay", 4, 4)
	require.Error(t, err)
	_, err = s.RanchAdmin(ctx, admin, &c.RanchShop)
	require.Error(t, err)
	var card int64
	require.NoError(t, db.QueryRow("SELECT card_id FROM ranch_purchases WHERE user_id=$1 ORDER BY id LIMIT 1", uid).Scan(&card))
	require.Error(t, s.Activate(ctx, other, card))
	require.NoError(t, s.Activate(ctx, uid, card))
	require.Error(t, s.Activate(ctx, uid, card))
	wallet, err := s.User(ctx, uid)
	require.NoError(t, err)
	var u struct{ Cards []struct{ Ranch bool } }
	require.NoError(t, json.Unmarshal(wallet, &u))
	require.Len(t, u.Cards, 2)
	require.True(t, u.Cards[0].Ranch)

	// Force a late unique-constraint failure after reservation and issuance.
	run("INSERT INTO ranch_purchases(user_id,player_version,product,name,points) VALUES($1,2,0,'test',1)", other)
	_, err = act(other, "pay", 0, 2)
	require.Error(t, err)
	run("DELETE FROM ranch_purchases WHERE user_id=$1", other)
	v, err = s.Ranch(ctx, other, false, nil)
	require.NoError(t, err)
	require.Equal(t, 50, v.State.Pts)
	require.Equal(t, 4, v.Goods[0].Stock)
	var n int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM model_cards WHERE user_id=$1", other).Scan(&n))
	require.Zero(t, n)
	c, err = s.RanchAdmin(ctx, admin, nil)
	require.NoError(t, err)
	require.Equal(t, 6., c.Held)
	// Closing redemption or running out of budget must not consume points,
	// stock, or the player's weekly allowance. The farm remains accessible.
	c.Rules.Exchange = false
	c, err = s.RanchAdmin(ctx, admin, &c.RanchShop)
	require.NoError(t, err)
	_, err = act(other, "pay", 0, 2)
	require.Error(t, err)
	c.Rules.Exchange = true
	c.Budget = 8.99
	c, err = s.RanchAdmin(ctx, admin, &c.RanchShop)
	require.NoError(t, err)
	v, err = s.Ranch(ctx, other, false, nil)
	require.NoError(t, err)
	require.True(t, v.Goods[0].OverBudget)
	require.Zero(t, v.Budget)
	require.Zero(t, v.Held)
	_, err = act(other, "pay", 0, 2)
	require.Error(t, err)
	v, err = s.Ranch(ctx, other, false, nil)
	require.NoError(t, err)
	require.Equal(t, 50, v.State.Pts)
	require.Equal(t, 4, v.Goods[0].Stock)
	require.Zero(t, v.State.Half)
	c.Budget = 9
	c.Goods[0].Stock = 1
	c, err = s.RanchAdmin(ctx, admin, &c.RanchShop)
	require.NoError(t, err)
	run("UPDATE ranch_players SET state=jsonb_set(state,'{week}','-1') WHERE user_id=$1", uid)
	wins.Store(0)
	start := time.Now()
	for _, a := range []struct{ id, v int64 }{{uid, 4}, {other, 2}} {
		wg.Go(func() {
			if _, e := act(a.id, "pay", 0, a.v); e == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())
	c, err = s.RanchAdmin(ctx, admin, nil)
	require.NoError(t, err)
	require.Zero(t, c.Goods[0].Stock)
	require.Equal(t, 9., c.Held)
	t.Log("last item race", time.Since(start))
}
