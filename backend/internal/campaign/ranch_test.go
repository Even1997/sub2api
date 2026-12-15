package campaign

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRanchClockAndGates(t *testing.T) {
	// A Sunday start must not shift weekly limits to Sunday.
	now := time.Date(2026, 12, 13, 19, 59, 0, 0, ranchZone)
	f := newFarm(now)
	f.advance(now)
	r := ranchRules{Payout: 50, Tide: 4, Bake: 120, Wood: 2, Seed: 8}
	run := func(a string, i int) error { return f.act(RanchAction{Action: a, Index: i}, r) }
	require.Error(t, run("wait", 0))
	require.Error(t, run("dairy", 0))
	require.NoError(t, run("gather", 0))
	require.Equal(t, 4, f.Items["egg"])
	require.Error(t, run("gather", 0))
	require.NoError(t, run("meal", 0))
	require.Error(t, run("sail", 0))
	require.NoError(t, run("meal", 0))
	require.NoError(t, run("sail", 0))
	require.Error(t, run("claim", 0))
	f.advance(now.Add(3 * time.Minute))
	require.NoError(t, run("claim", 0))
	require.Error(t, run("claim", 0))
	require.Error(t, run("unlock", 1))
	require.Error(t, run("unlock", 15))
	require.NoError(t, run("stars", 0))
	require.Error(t, run("stars", 0))
	f.advance(now.Add(4 * time.Hour))
	require.NoError(t, run("gather", 0))
	require.NoError(t, run("meal", 0))
	require.Equal(t, 150, f.Pts)
	require.Equal(t, 3, f.Done)
	f.Bought[0] = 2
	f.Half = 2
	f.advance(now.Add(4*time.Hour + time.Minute))
	require.Equal(t, 150, f.Pts)
	require.Equal(t, 3, f.BestDay)
	require.Zero(t, f.Half)
	require.Empty(t, f.Bought)
	require.Zero(t, f.Done)
	require.Equal(t, 1, f.Week)
	f.advance(now.Add(40 * time.Hour))
	require.NoError(t, run("egg", 0))
	require.Equal(t, 4, f.Items["egg"])
	f.Until = f.T + 8
	f.advance(now.Add(80 * time.Hour))
	require.Equal(t, 8, f.Items["egg"])
	f.Journal.Level = 5
	f.Journal.Entered = 4
	f.Wood = 4
	require.NoError(t, run("unlock", 5))
	require.Error(t, run("unlock", 5))
	require.Equal(t, 2, f.Wood)
}

func TestRanchFirstIslandRequiresClaim(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, ranchZone)
	f := newFarm(now)
	f.advance(now)
	a := RanchAction{Action: "takeShot", Photo: &layout{M: map[string]int{"tower": 9, "lily": 5, "fir": 0}}}
	require.Error(t, f.island(a))
	require.Zero(t, f.Journal.stamps(0))
	require.False(t, f.Cape)
	require.Zero(t, f.Journal.Level)
	require.Zero(t, f.Pts)
	require.Error(t, f.island(RanchAction{Action: "unlock", Index: 1}))
	f.Wood, f.Seeds = 3, 1
	f.Total = 2
	require.NoError(t, f.act(RanchAction{Action: "sail"}, ranchRules{}))
	require.Error(t, f.island(a))
	f.advance(now.Add(3 * time.Minute))
	require.Error(t, f.island(a))
	require.NoError(t, f.act(RanchAction{Action: "claim"}, ranchRules{}))
	require.NoError(t, f.island(a))
	require.Error(t, f.island(RanchAction{Action: "takeShot", Index: 3, Photo: &layout{
		M: map[string]int{"barn": 0, "cow": 1, "pool": 2, "rose": 11},
	}}))
	build := RanchAction{Action: "found"}
	require.Error(t, f.island(build))
	a.Index = 1
	require.NoError(t, f.island(a))
	require.NoError(t, f.island(build))
	require.Equal(t, 1, f.Journal.Level)
	require.Equal(t, 2, f.Journal.stamps(0))
	require.Error(t, f.island(RanchAction{Action: "unlock", Index: 1}))
}

func TestRanchRejectsForgedPhotos(t *testing.T) {
	f := newFarm(time.Now())
	f.Cape = true
	v := layout{M: map[string]int{"tower": 9, "lily": 5, "fir": 0}}
	shot := func(i int) error { return f.island(RanchAction{Action: "takeShot", Index: i, Photo: &v}) }
	require.NoError(t, shot(0))
	require.Error(t, shot(48))
	require.Error(t, shot(3))
	v.M["fir"] = 9
	require.Error(t, shot(0))
	v.M["fir"] = 99
	require.Error(t, shot(0))
	v.M["fir"] = 1
	v.M["lily"] = 0
	require.Error(t, shot(0))
	v.M["lily"] = 5
	v.Tone = 8
	require.Error(t, shot(0))
	v.Tone = 2
	v.Angle = 1
	require.NoError(t, shot(0))
	require.True(t, f.Journal.SideShot)
	require.Equal(t, 0, f.Journal.Photos[0].V.Tone)
}
func TestRanchRejectsInvalidShop(t *testing.T) {
	shop := RanchShop{shopSettings: shopSettings{Budget: 100, Rules: ranchRules{Payout: 50, Weekly: 2, Bake: 2, Tide: 1, Wood: 2, Seed: 8}}}
	for _, k := range []string{"ticket", "land", "bot", "wheat"} {
		shop.Goods = append(shop.Goods, product{Kind: k, Name: k, Model: "sample", Price: 50, Rate: 5, Hours: 24, ValidHours: 1, Cap: 1})
	}
	require.NoError(t, shop.validate(shop))
	shop.Rules.Weekly = 3
	require.Error(t, shop.validate(shop))
	shop.Rules.Weekly = 2
	shop.Goods[0].Rate = 4.99
	require.Error(t, shop.validate(shop))
	shop.Goods[0].Rate = 5
	shop.Goods[0].Limit = -1
	require.Error(t, shop.validate(shop))
	shop.Goods[0].Limit = 0
	shop.Goods[0].Cap = 0
	require.Error(t, shop.validate(shop))
}
