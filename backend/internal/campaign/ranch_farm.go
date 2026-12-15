package campaign

import (
	"math/bits"
	"math/rand/v2"
	"time"
)

// Clock values are hours since local midnight on the date the farm started.
var ranchZone = time.FixedZone("Asia/Shanghai", 8*3600)

func ranchMonday(now time.Time) time.Time {
	t := now.In(ranchZone)
	return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, ranchZone)
}

type RanchAction struct {
	Action      string  `json:"action"`
	Index       int     `json:"index"`
	Version     int64   `json:"version"`
	ShopVersion int64   `json:"shopVersion"`
	Photo       *layout `json:"photo"`
}
type job struct {
	I   int     `json:"i"`
	End float64 `json:"end"`
	Who string  `json:"who,omitempty"`
}
type journal struct {
	Level     int           `json:"level"`
	Entered   int           `json:"entered"`
	Photos    map[int]photo `json:"photos"`
	Swaps     []int         `json:"swaps"`
	Paid      bool          `json:"paid"`
	Finished  int           `json:"finished"`
	SideShot  bool          `json:"sideShot"`
	LightBits int           `json:"lightBits"`
}
type photo struct {
	Day int    `json:"day"`
	V   layout `json:"v"`
}
type farm struct {
	Epoch     int64              `json:"epoch"`
	T         float64            `json:"t"`
	Week      int                `json:"week"`
	Pts       int                `json:"pts"`
	Done      int                `json:"done"`
	Earned    int                `json:"earned"`
	Total     int                `json:"total"`
	BestDay   int                `json:"bestDay"`
	Dairy     int                `json:"dairyOrders"`
	Items     map[string]int     `json:"items"`
	Due       map[string]float64 `json:"due"`
	Until     float64            `json:"until"`
	Cow       bool               `json:"cow"`
	Cape      bool               `json:"cape"`
	Feed      int                `json:"feed"`
	Trip      *job               `json:"trip"`
	Oven      *job               `json:"oven"`
	Bakes     int                `json:"bakes"`
	Wood      int                `json:"wood"`
	Seeds     int                `json:"seeds"`
	Voyages   int                `json:"voyages"`
	LaunchDay int                `json:"launchDay"`
	Fish      map[string]int     `json:"fish"`
	Bait      int                `json:"bait"`
	Bite      float64            `json:"bite"`
	ReelEnd   float64            `json:"reelEnd"`
	TideEnd   float64            `json:"tideEnd"`
	Portrait  *int               `json:"portrait"`
	Bought    map[int]int        `json:"bought"`
	Half      int                `json:"half"`
	Journal   journal            `json:"journal"`
}

func newFarm(now time.Time) *farm {
	t := now.In(ranchZone)
	epoch := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, ranchZone)
	h := t.Sub(epoch).Hours()
	return &farm{Epoch: epoch.Unix(), LaunchDay: -1, Items: map[string]int{"wheat": 0, "egg": 0, "milk": 0}, Due: map[string]float64{"wheat": h - 4, "egg": h - 4},
		Fish: map[string]int{}, Bought: map[int]int{}, Journal: journal{Photos: map[int]photo{}, Swaps: []int{}}}
}
func (s *farm) day() int { return int(s.T / 24) }
func (s *farm) collect(k string, t float64, limit int) int {
	due, exists := s.Due[k]
	if !exists || t < due {
		return 0
	}
	qty, period := 2, 4.0
	if k == "milk" {
		qty, period = 1, 8
	}
	grown := 1 + int((t-due)/period)
	kept := min(limit, grown)
	n := min(kept, (12-s.Items[k])/qty)
	if n < 1 {
		return 0
	}
	s.Items[k] += qty * n
	if grown >= limit {
		s.Due[k] = t + float64(n-kept+1)*period
	} else {
		s.Due[k] = due + float64(n)*period
	}
	return n * qty
}
func (s *farm) advance(now time.Time) {
	t := max(s.T, now.Sub(time.Unix(s.Epoch, 0)).Hours())
	if s.T < s.Until {
		for k := range s.Due {
			s.collect(k, min(s.Until, t), 6)
		}
	}
	if int(t/24) != s.day() {
		s.Done = 0
		s.Earned = 0
	}
	w := int(ranchMonday(now).Sub(ranchMonday(time.Unix(s.Epoch, 0))).Hours() / 168)
	if w > s.Week {
		s.Week = w
		s.Half = 0
		s.Bought = map[int]int{}
	}
	s.T = t
}

var ranchFish = [...]string{"橘尾鲷", "青鳍鲭", "金斑鲈", "珊瑚鲷", "暮光鳐", "红帆鲷", "月纹鲳", "星点鲈", "蓝焰鳍"}

func (s *farm) fishLights() int {
	mask := 0
	for i, f := range ranchFish {
		if s.Fish[f] > 0 {
			mask |= 1 << (i / 3)
		}
	}
	return mask
}
func (s *farm) act(a RanchAction, r ranchRules) error {
	i := a.Index
	bad := invalid("当前进度或材料不满足条件，请刷新牧场")
	switch a.Action {
	case "gather", "egg", "milk", "wheat":
		n := 0
		for k := range s.Due {
			if a.Action == "gather" || a.Action == k {
				n += s.collect(k, s.T, 2)
			}
		}
		if n == 0 {
			return invalid("还没有可收获的农产，或仓库已满")
		}
	case "meal", "dairy":
		if a.Action == "meal" {
			if s.Items["egg"] < 2 || s.Items["wheat"] < 1 {
				return bad
			}
			s.Items["egg"] -= 2
			s.Items["wheat"]--
		} else {
			if s.Items["milk"] < 1 {
				return bad
			}
			s.Items["milk"]--
			s.Dairy++
		}
		s.Done++
		s.Total++
		s.BestDay = max(s.BestDay, s.Done)
		s.Pts += r.Payout
		s.Earned += r.Payout
	case "fert":
		if s.Feed == 0 || s.Due["wheat"] <= s.T {
			return bad
		}
		s.Feed--
		s.Due["wheat"] = s.T
	case "bake":
		if s.Oven != nil || s.Items["wheat"] < 1 {
			return bad
		}
		s.Items["wheat"]--
		mins, guest := r.Bake, "访客"
		if s.Bakes == 0 {
			mins, guest = 1, "小兔"
		} else if s.Bakes == 1 {
			guest = "白鹭"
		}
		s.Oven = &job{End: s.T + float64(mins)/60, Who: guest}
	case "serve":
		if s.Oven == nil || s.T < s.Oven.End {
			return bad
		}
		s.Oven = nil
		s.Bakes++
		s.Bait++
	case "sail":
		if i < 0 || i > 2 || s.Trip != nil {
			return bad
		}
		if i == 0 {
			if s.Cape || s.Total < 2 {
				return bad
			}
		} else {
			if !s.Cape || s.Total < 6 || s.Done < 2 || s.LaunchDay == s.day() {
				return bad
			}
			s.LaunchDay = s.day()
		}
		s.Trip = &job{I: i, End: s.T + [3]float64{.05, float64(r.Wood), float64(r.Seed)}[i]}
	case "claim":
		if s.Trip == nil || s.Trip.End > s.T {
			return bad
		}
		switch s.Trip.I {
		case 0:
			s.Cape = true
		case 1:
			s.Wood++
			s.Voyages++
		case 2:
			s.Seeds++
			s.Voyages++
		}
		s.Trip = nil
	case "construct":
		if s.Cow || s.Wood < 2 || s.Seeds < 1 {
			return bad
		}
		s.Wood -= 2
		s.Seeds--
		s.Journal.Paid = true
		s.barn()
	case "stars":
		if s.T < s.TideEnd {
			return invalid("本轮海星奖励已领取")
		}
		s.TideEnd = s.T + float64(r.Tide)
		s.Bait++
	case "cast":
		if s.T < s.ReelEnd {
			return invalid("鱼竿还在水里，稍后再试")
		}
		s.Bite = s.T + (1.6+rand.Float64()*2.9)/3600
		s.ReelEnd = s.Bite + 2.6/3600
		if s.Bait > 0 {
			s.Bait--
			s.ReelEnd += 2.0 / 3600
		}
	case "reel":
		if i < 0 || i > 2 || s.Bite == 0 || s.T < s.Bite || s.T > s.ReelEnd {
			return invalid("还没咬钩或鱼已游走")
		}
		f := ranchFish[i*3+rand.IntN(3)]
		for _, v := range ranchFish[i*3 : i*3+3] {
			if s.Fish[v] == 0 {
				f = v
				break
			}
		}
		s.Fish[f] = max(s.Fish[f], 15+rand.IntN(63))
		s.Bite = 0
		s.ReelEnd = 0
	case "pickFace":
		ok := [...]bool{true, s.Total > 0, s.Bakes > 0, s.Cape, s.TideEnd > 0, s.fishLights()&4 != 0, s.Cow, len(s.Journal.Photos) > 0, s.Voyages >= 4, s.Journal.Level >= 4, s.Until > 0}
		if i < 0 || i >= len(ok) || !ok[i] {
			return bad
		}
		s.Portrait = &i
	default:
		return s.island(a)
	}
	return nil
}
func (s *farm) barn() { s.Cow = true; s.Due["milk"] = s.T + 8 }

var buildingCosts = [...][2]int{{3, 1}, {4, 3}, {5, 2}, {2, 5}, {4, 3}, {5, 2}, {3, 4}, {4, 3}, {3, 4}, {2, 5}, {5, 2}, {4, 3}, {3, 4}, {4, 3}, {3, 4}, {5, 2}}

func (j *journal) stamps(n int) int {
	count := 0
	for i := 3 * n; i < 3*n+3; i++ {
		if j.Photos[i].Day > 0 {
			count++
		}
	}
	return count
}
func (s *farm) island(a RanchAction) error {
	j, i := &s.Journal, a.Index
	bad := invalid("请按海图顺序完成任务并备齐材料")
	// The garden's three letters are playable on day one. The trial
	// still gates construction, trading and the rest of the archipelago.
	if i < 0 || (!s.Cape && (a.Action != "takeShot" || i >= 3)) {
		return bad
	}
	if a.Action == "takeShot" {
		id := i
		if i >= 48 {
			if j.Level != 16 || i-48 > s.Week-j.Finished {
				return bad
			}
			id = (i - 48) * 7 % 48
		}
		if id/3 > j.Entered || a.Photo == nil || !validPhoto(i, id, *a.Photo) {
			return invalid("请先完成已解锁岛屿的布置要求")
		}
		j.SideShot = j.SideShot || a.Photo.Angle != 0
		j.LightBits |= 1 << a.Photo.Tone
		if j.Photos[i].Day == 0 {
			j.Photos[i] = photo{Day: s.day() + 1, V: *a.Photo}
		}
		return nil
	}
	if i != j.Level || i >= len(buildingCosts) {
		return bad
	}
	if a.Action == "unlock" {
		gates := [...]bool{false, s.Dairy >= 1, s.Bakes >= 2, j.Photos[2].Day > 0, s.TideEnd > 0, s.Wood >= 2, s.Items["wheat"] >= 3, s.fishLights()&4 != 0, j.stamps(3) == 3, s.fishLights() == 7, j.SideShot, s.Portrait != nil, len(s.Fish) >= 6, j.Photos[26].Day > 0, bits.OnesCount(uint(j.LightBits)) == 3, s.BestDay >= 3}
		if i != j.Entered+1 || !gates[i] {
			return bad
		}
		if i == 5 {
			s.Wood -= 2
		}
		if i == 6 {
			s.Items["wheat"] -= 3
		}
		j.Entered = i
		return nil
	}
	if i != j.Entered {
		return bad
	}
	logs, seeds := buildingCosts[i][0], buildingCosts[i][1]
	if i == 0 && j.Paid {
		logs -= 2
		seeds--
	}
	switch a.Action {
	case "barter":
		for _, v := range j.Swaps {
			if v == i {
				return bad
			}
		}
		if s.Wood < logs && s.Seeds > seeds {
			s.Wood++
			s.Seeds--
		} else if s.Wood > logs && s.Seeds < seeds {
			s.Wood--
			s.Seeds++
		} else {
			return bad
		}
		j.Swaps = append(j.Swaps, i)
	case "found":
		if s.Wood < logs || s.Seeds < seeds || j.stamps(i) < 2 {
			return bad
		}
		s.Wood -= logs
		s.Seeds -= seeds
		j.Level++
		if i == 0 && !s.Cow {
			s.barn()
		}
		if j.Level == 16 {
			j.Finished = s.Week
		}
	default:
		return invalid("未知牧场操作")
	}
	return nil
}
