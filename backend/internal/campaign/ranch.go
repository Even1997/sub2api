package campaign

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	infra "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type product struct {
	OverBudget bool    `json:"overBudget,omitempty"`
	Kind       string  `json:"kind"`
	Name       string  `json:"name"`
	Price      int     `json:"price"`
	Limit      int     `json:"limit"`
	On         bool    `json:"on"`
	Model      string  `json:"model,omitempty"`
	Rate       float64 `json:"rate,omitempty"`
	Cap        float64 `json:"cap,omitempty"`
	Hours      int     `json:"hours,omitempty"`
	ValidHours int     `json:"validHours,omitempty"`
	Stock      int     `json:"stock"`
}
type ranchRules struct {
	Payout   int    `json:"payout"`
	Weekly   int    `json:"weekly"`
	Exchange bool   `json:"exchange"`
	Message  string `json:"message"`
	Bake     int    `json:"bake"`
	Tide     int    `json:"tide"`
	Wood     int    `json:"wood"`
	Seed     int    `json:"seed"`
}
type shopSettings struct {
	Goods  []product  `json:"goods"`
	Rules  ranchRules `json:"rules"`
	Budget float64    `json:"budget"`
}
type RanchShop struct {
	shopSettings
	Public   bool    `json:"public"`
	Version  int64   `json:"shopVersion"`
	Revision int64   `json:"revision"`
	Held     float64 `json:"held"`
	issuer   sql.NullInt64
	now      time.Time
}
type RanchView struct {
	RanchShop
	State         *farm           `json:"s,omitempty"`
	PlayerVersion int64           `json:"version"`
	History       json.RawMessage `json:"history,omitempty"`
}

func cents(v float64) int64 { return int64(math.Round(v * 100)) }
func exact(n float64) bool  { return math.Abs(n*100-math.Round(100*n)) < 1e-7 }
func (c *RanchShop) validate(prev RanchShop) error {
	r := c.Rules
	if r.Payout < 1 || r.Payout > 500 || r.Weekly < 1 || r.Weekly > 2 || utf8.RuneCountInString(r.Message) > 64 ||
		r.Bake < 1 || r.Bake > 1440 || r.Tide < 1 || r.Tide > 24 || r.Wood < 1 || r.Wood > 24 || r.Seed < 1 || r.Seed > 24 {
		return invalid("请检查积分、限兑次数和生产时间")
	}
	if !exact(c.Budget) || c.Budget < prev.Held || c.Budget > 999999 {
		return invalid("预算超出范围或低于本周已预留金额")
	}
	if len(c.Goods) < max(4, len(prev.Goods)) || len(c.Goods) > 100 {
		return invalid("请保留原商品，可通过下架停止销售，最多 100 项")
	}
	for i, g := range c.Goods {
		c.Goods[i].OverBudget = false
		kind := "ticket"
		if i < len(prev.Goods) {
			kind = prev.Goods[i].Kind
		}
		if g.Kind != kind || strings.TrimSpace(g.Name) == "" || utf8.RuneCountInString(g.Name) > 24 || g.Price < 1 || g.Price > 99999 || g.Limit < 0 || g.Limit > 9999 {
			return invalid("商品类型、售价或限购不正确")
		}
		if kind != "ticket" {
			continue
		}
		if !modelID.MatchString(g.Model) || g.Rate < 5 || g.Rate > 9.9 || math.Abs(g.Rate*10-math.Round(g.Rate*10)) > 1e-7 ||
			g.Cap < .01 || g.Cap > 10000 || !exact(g.Cap) || g.Hours < 1 || g.Hours > 8760 || g.ValidHours < 1 || g.ValidHours > 8760 || g.Stock < 0 || g.Stock > 999999 {
			return invalid("请检查模型、折扣、库存、减免上限和时效")
		}
	}
	return nil
}

// A regular farm action locks only the player's row. Redemptions lock shop
// first, then player; operator changes take the same shop lock.
func readShop(ctx context.Context, tx *sql.Tx, lock bool) (RanchShop, error) {
	var c RanchShop
	var raw []byte
	q := `SELECT public_access,version,stock_revision,edited_by,settings,week_start::text,reserved_cents
 FROM ranch_shop WHERE id=1`
	if lock {
		q += " FOR UPDATE"
	}
	var held int64
	var monday string
	err := tx.QueryRowContext(ctx, q).Scan(&c.Public, &c.Version, &c.Revision, &c.issuer, &raw, &monday, &held)
	if err != nil {
		return c, err
	}
	// Capture once after the shop lock. All weekly checks and the issued card
	// must use the same instant, even for a request spanning Monday midnight.
	c.now = time.Now()
	if monday == ranchMonday(c.now).Format(time.DateOnly) {
		c.Held = float64(held) / 100
	}
	return c, json.Unmarshal(raw, &c.shopSettings)
}

func (s *Service) RanchAdmin(ctx context.Context, actor int64, change *RanchShop) (v RanchView, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		c, e := readShop(ctx, tx, change != nil)
		if e != nil {
			return e
		}
		if change != nil {
			if actor <= 0 || c.Version != change.Version || c.Revision != change.Revision {
				return conflict("商店配置或库存已变化，请刷新后核对")
			}
			if e = change.validate(c); e != nil {
				return e
			}
			raw, e := json.Marshal(change.shopSettings)
			if e != nil {
				return e
			}
			_, e = tx.ExecContext(ctx, `UPDATE ranch_shop SET public_access=$1,settings=$2::jsonb,version=version+1,edited_by=$3 WHERE id=1`, change.Public, string(raw), actor)
			if e != nil {
				return e
			}
			c, e = readShop(ctx, tx, false)
			if e != nil {
				return e
			}
		}
		v.RanchShop = c
		var raw []byte
		e = tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(t),'[]') FROM (
 SELECT p.user_id,p.name,p.points,c.id,c.model,c.issued_at,c.valid_until,c.ends_at,c.revoked,c.cap,c.used
 FROM ranch_purchases p JOIN model_cards c ON p.card_id=c.id WHERE p.card_id IS NOT NULL ORDER BY p.id DESC LIMIT 100) t`).Scan(&raw)
		v.History = raw
		return e
	})
	return
}

func (s *Service) Ranch(ctx context.Context, uid int64, admin bool, a *RanchAction) (v RanchView, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		buy := a != nil && a.Action == "pay"
		c, e := readShop(ctx, tx, buy)
		if e != nil {
			return e
		}
		if !c.Public && !admin {
			return infra.Forbidden("RANCH_CLOSED", "牧场尚未对外开放")
		}
		var raw []byte
		query := "SELECT version,state FROM ranch_players WHERE user_id=$1"
		if a != nil {
			query += " FOR UPDATE"
		}
		e = tx.QueryRowContext(ctx, query, uid).Scan(&v.PlayerVersion, &raw)
		now := c.now
		if e == sql.ErrNoRows {
			v.State = newFarm(now)
		} else if e != nil {
			return e
		} else if e = json.Unmarshal(raw, &v.State); e != nil {
			return e
		}
		f := v.State
		f.advance(now)
		if a != nil {
			if v.PlayerVersion != a.Version || c.Version != a.ShopVersion {
				return conflict("进度或规则已更新，请重新确认")
			}
			if buy {
				e = c.buy(ctx, tx, uid, f, *a, now)
			} else {
				e = f.act(*a, c.Rules)
			}
			if e != nil {
				return e
			}
			raw, e = json.Marshal(f)
			if e != nil {
				return e
			}
			// New players can have two first requests; only one INSERT may win.
			e = tx.QueryRowContext(ctx, `INSERT INTO ranch_players(user_id,state,version) VALUES ($1,$2::jsonb,1)
    ON CONFLICT(user_id) DO UPDATE SET state=excluded.state,version=ranch_players.version+1,updated_at=now()
    WHERE ranch_players.version=$3 RETURNING version`, uid, string(raw), a.Version).Scan(&v.PlayerVersion)
			if e != nil {
				return e
			}
		}
		// Players need availability, not the operator's global budget.
		for i := range c.Goods {
			g := &c.Goods[i]
			g.OverBudget = g.Kind == "ticket" && cents(g.Cap)+cents(c.Held) > cents(c.Budget)
		}
		c.Budget, c.Held, c.Revision = 0, 0, 0
		v.RanchShop = c
		return nil
	})
	return
}

func (c *RanchShop) buy(ctx context.Context, tx *sql.Tx, uid int64, f *farm, a RanchAction, now time.Time) error {
	i := a.Index
	if i < 0 || i >= len(c.Goods) {
		return invalid("商品不存在")
	}
	g := &c.Goods[i]
	if !g.On || g.Price > f.Pts || (g.Limit > 0 && f.Bought[i] >= g.Limit) {
		return conflict("商品已下架、积分不足或已达本周限购")
	}
	var cardID *int64
	switch g.Kind {
	case "bot":
		f.Until = max(f.T, f.Until) + 168
		f.advance(now)
	case "land":
		if f.Cow {
			return conflict("已经扩建过奶牛场")
		}
		f.barn()
	case "wheat":
		f.Feed++
	case "ticket":
		percent := int(math.Round(g.Rate * 10))
		if !c.Rules.Exchange || !c.issuer.Valid || g.Stock < 1 || cents(c.Held)+cents(g.Cap) > cents(c.Budget) {
			return conflict("暂不可换券，请检查库存或本周预算")
		}
		if percent == 50 {
			if f.Half >= c.Rules.Weekly {
				return conflict("本周五折卡已兑完")
			}
			f.Half++
		}
		spec, e := json.Marshal(map[string]any{"source": "ranch", "model": g.Model, "pay_percent": percent, "cap": g.Cap, "hours": g.Hours, "valid_hours": g.ValidHours})
		if e != nil {
			return e
		}
		key := fmt.Sprintf("ranch:%d:%d", uid, a.Version)
		var id int64
		e = tx.QueryRowContext(ctx, `INSERT INTO model_cards(user_id,ordinal,issuer_id,issue_key,note,manual_spec,model,pay_percent,hours,cap,issued_at,valid_from,valid_until)
   VALUES($1,1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10,$10,$11) RETURNING id`,
			uid, c.issuer.Int64, key, g.Name, string(spec), g.Model, percent, g.Hours, g.Cap, now, now.Add(time.Duration(g.ValidHours)*time.Hour)).Scan(&id)
		if e != nil {
			return e
		}
		cardID = &id
		g.Stock--
		c.Revision++
		total := cents(c.Held) + cents(g.Cap)
		c.Held = float64(total) / 100
		_, e = tx.ExecContext(ctx, `UPDATE ranch_shop SET settings=jsonb_set(settings,ARRAY['goods',$1,'stock'],to_jsonb($2::int)),
   week_start=$3,reserved_cents=$4,stock_revision=stock_revision+1 WHERE id=1`, fmt.Sprint(i), g.Stock, ranchMonday(now).Format(time.DateOnly), total)
		if e != nil {
			return e
		}
	default:
		return invalid("商品类型无效")
	}
	f.Pts -= g.Price
	f.Bought[i]++
	_, e := tx.ExecContext(ctx, `INSERT INTO ranch_purchases(user_id,player_version,product,name,points,card_id) VALUES($1,$2,$3,$4,$5,$6)`, uid, a.Version, i, g.Name, g.Price, cardID)
	return e
}
