package campaign

// Validate the actual 3 x 4 board, not the client's hint sequence.
// The slot names and check order correspond to frontend/src/views/ranch/missions.js.
type layout struct {
	M      map[string]int `json:"m"`
	Turns  map[string]int `json:"turns"`
	Tone   int            `json:"tone"`
	Angle  int            `json:"angle"`
	Recipe int            `json:"recipe"`
}

func absGrid(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
func row(i int) int      { return i / 4 }
func col(i int) int      { return i % 4 }
func dist(i, j int) int  { return absGrid(row(i)-row(j)) + absGrid(col(i)-col(j)) }
func near(i, j int) bool { return dist(i, j) == 1 }
func chain(p ...int) bool {
	for i := 1; i < len(p); i++ {
		if !near(p[i-1], p[i]) {
			return false
		}
	}
	return true
}
func coastSide(i int) bool { return i >= 8 }

var scenePieces = [...][]string{
	{"tower", "lily", "fir"},
	{"tower", "lily", "fir"},
	{"cabin", "trail", "gate", "lily", "rose", "fir"},
	{"barn", "cow", "pool", "rose"},
	{"veg", "post", "post2", "cow", "bunny"},
	{"barn", "cabin", "gate"},
	{"field", "mill", "bread"},
	{"fir", "hamper", "lily", "mill"},
	{"mill", "bread", "hamper", "oak"},
	{"lily", "rose", "pool"},
	{"rose", "sunflower", "fir", "pool"},
	{"lily", "pink", "rose", "pool"},
	{"pond", "rock", "stone", "crab"},
	{"pond", "crab", "stone", "rock"},
	{"rock", "pond", "stone", "crab", "reed"},
	{"fir", "oak", "cabin"},
	{"cabin", "fir", "oak", "hedge"},
	{"fox", "fir", "oak", "cabin", "hedge"},
	{"hive", "rose", "lily", "barn"},
	{"gate", "trail", "barn", "hive", "rose"},
	{"hive", "sunflower", "rose", "lily", "bee"},
	{"lamp", "ship", "owl"},
	{"lamp", "lamp2", "gate", "ship"},
	{"owl", "fir", "lamp", "lamp2", "ship"},
	{"spring", "pipe", "field"},
	{"spring", "bend", "pipe", "field"},
	{"spring", "cross", "pipe", "bend", "field", "veg"},
	{"pond", "reed", "egret", "owl"},
	{"rock", "pond", "reed", "gull", "egret"},
	{"owl", "reed", "pond", "gull", "lamp"},
	{"red", "blue", "yellow"},
	{"red", "blue", "yellow", "fir"},
	{"red", "blue", "yellow", "gate"},
	{"tower", "lily", "fir"},
	{"egret", "bunny", "fox", "fir", "lily", "pond"},
	{"tower", "egret", "bunny", "fox", "mill"},
	{"rock", "pink", "crab", "reed"},
	{"pond", "stone", "rock", "crab", "ship"},
	{"egret", "ship", "pink", "pond"},
	{"spring", "bend", "pipe", "field"},
	{"spring", "pipe", "bend", "field"},
	{"spring", "cross", "bend", "pipe", "veg", "field"},
	{"lamp", "lamp2", "bunny", "owl"},
	{"fir", "owl", "oak", "fox", "gate"},
	{"lamp", "lamp2", "mill", "hog"},
	{"red", "blue", "gate", "mill"},
	{"bread", "hamper", "bunny", "fox", "cow"},
	{"tower", "gull", "bunny", "fox", "ship", "yellow"},
}

func validPhoto(number, id int, v layout) bool {
	m := v.M
	if id < 0 || id >= len(scenePieces) || len(m) != len(scenePieces[id]) || v.Tone < 0 || v.Tone > 2 || v.Angle < -1 || v.Angle > 1 || v.Recipe < 0 || v.Recipe > 3 {
		return false
	}
	var occupied [12]bool
	for _, name := range scenePieces[id] {
		i, ok := m[name]
		if !ok || i < 0 || i >= 12 || occupied[i] {
			return false
		}
		occupied[i] = true
	}
	for name, n := range v.Turns {
		if _, ok := m[name]; !ok || n < 0 || n > 3 || (name != "pipe" && name != "cross" && name != "bend") {
			return false
		}
	}
	if number >= 48 {
		week := number - 48
		tone := (week + 1) % 3
		angle := -1
		if week%2 == 1 {
			angle = 1
		}
		switch id {
		case 5:
			angle = 0
		case 21, 22, 23, 35, 42:
			tone = 2
		case 29, 33, 38:
			tone = 1
		case 30:
			angle = 1
		case 32, 47:
			tone = 1
			angle = -1
		case 44:
			tone = 2
			angle = 1
		}
		if v.Tone != tone || v.Angle != angle {
			return false
		}
	}
	vacant := func(test func(int) bool) int {
		for i, used := range occupied {
			if !used && test(i) {
				return i
			}
		}
		return -1
	}
	birdSeat := func() int { return vacant(func(i int) bool { return coastSide(i) && near(i, m["tower"]) }) }
	heronOK := func() bool { return coastSide(m["tower"]) && near(m["lily"], m["tower"]) && birdSeat() != -1 }
	shadeSeat := func() int {
		return vacant(func(i int) bool {
			return i != birdSeat() && near(i, m["fir"]) && near(i, m["lily"]) && !near(i, m["tower"])
		})
	}
	switch id {
	case 0: // 白鹭歇脚
		return heronOK()
	case 1: // 共用树荫
		return heronOK() && shadeSeat() != -1
	case 2: // 花园步道
		return row(m["cabin"]) == 0 && coastSide(m["gate"]) && chain(m["cabin"], m["trail"], m["gate"]) &&
			near(m["lily"], m["trail"]) && near(m["rose"], m["trail"]) &&
			vacant(func(i int) bool { return near(i, m["fir"]) && near(i, m["rose"]) }) != -1
	case 3: // 小牛喝水
		return chain(m["barn"], m["cow"], m["pool"]) &&
			!near(m["cow"], m["rose"]) && !near(m["pool"], m["rose"])
	case 4: // 菜地的出口
		return near(m["post"], m["veg"]) && near(m["post2"], m["veg"]) &&
			near(m["bunny"], m["veg"]) && !near(m["bunny"], m["cow"]) &&
			dist(m["veg"], m["cow"]) >= 3
	case 5: // 桥头全景
		return row(m["cabin"]) == row(m["barn"]) && absGrid(col(m["barn"])-col(m["cabin"])) == 2 &&
			coastSide(m["gate"]) && 2*(m["gate"]-4) == m["barn"]+m["cabin"] &&
			v.Angle == 0
	case 6: // 麦香出炉
		return chain(m["field"], m["mill"], m["bread"]) &&
			v.Recipe == 1
	case 7: // 林间午餐
		return chain(m["fir"], m["hamper"], m["lily"]) &&
			dist(m["mill"], m["hamper"]) >= 3 &&
			v.Recipe == 2
	case 8: // 两桌客人
		return chain(m["bread"], m["mill"], m["hamper"], m["oak"]) &&
			!near(m["bread"], m["oak"]) &&
			v.Recipe == 3
	case 9: // 胭脂色
		return near(m["lily"], m["rose"]) &&
			near(m["pool"], m["rose"])
	case 10: // 一米阳光
		return near(m["rose"], m["sunflower"]) && row(m["sunflower"]) == 1 &&
			dist(m["fir"], m["sunflower"]) >= 3 &&
			near(m["rose"], m["pool"])
	case 11: // 玻璃花窗
		return row(m["lily"]) == 0 && coastSide(m["rose"]) && chain(m["lily"], m["pink"], m["rose"]) &&
			near(m["pool"], m["pink"])
	case 12: // 潮水小径
		return row(m["pond"]) == 1 && chain(m["rock"], m["pond"], m["stone"]) && row(m["stone"]) == row(m["rock"]) && row(m["rock"]) == 1 &&
			!occupied[m["pond"]+4] &&
			near(m["crab"], m["rock"]) && row(m["crab"]) == 0
	case 13: // 小蟹晒背
		return coastSide(m["pond"]) && near(m["pond"], m["rock"]) &&
			near(m["stone"], m["crab"]) && dist(m["crab"], m["pond"]) >= 3
	case 14: // 退潮的礼物
		return chain(m["rock"], m["pond"], m["reed"]) &&
			coastSide(m["stone"]) && near(m["stone"], m["pond"]) &&
			near(m["crab"], m["rock"]) && !near(m["crab"], m["pond"])
	case 15: // 树梢回家
		return chain(m["fir"], m["oak"], m["cabin"]) &&
			!near(m["fir"], m["cabin"]) && row(m["cabin"]) == 1
	case 16: // 海景窗
		return row(m["cabin"]) == 0 && near(m["cabin"], m["fir"]) && near(m["cabin"], m["oak"]) &&
			!occupied[m["cabin"]+4] && !occupied[m["cabin"]+8] &&
			near(m["hedge"], m["fir"])
	case 17: // 松果快递
		return chain(m["fox"], m["fir"], m["oak"], m["cabin"]) &&
			near(m["hedge"], m["fir"]) && near(m["hedge"], m["cabin"])
	case 18: // 第一罐蜂蜜
		return near(m["hive"], m["rose"]) && near(m["hive"], m["lily"]) &&
			dist(m["hive"], m["barn"]) >= 2
	case 19: // 绕道送货
		return chain(m["gate"], m["trail"], m["barn"]) && coastSide(m["gate"]) &&
			chain(m["trail"], m["rose"], m["hive"]) && !near(m["hive"], m["barn"]) && !near(m["hive"], m["gate"])
	case 20: // 花蜜接力
		return chain(m["sunflower"], m["hive"], m["rose"], m["lily"]) &&
			near(m["bee"], m["rose"]) && !near(m["bee"], m["hive"])
	case 21: // 一盏引航灯
		return coastSide(m["ship"]) && near(m["ship"], m["lamp"]) &&
			dist(m["owl"], m["lamp"]) >= 3 &&
			v.Tone == 2
	case 22: // 夜航的两岸
		return near(m["lamp"], m["gate"]) && near(m["lamp2"], m["gate"]) && row(m["lamp"]) == row(m["lamp2"]) &&
			m["ship"] == m["gate"]+4 && coastSide(m["ship"]) &&
			v.Tone == 2
	case 23: // 给夜枭留暗处
		return near(m["owl"], m["fir"]) && min(dist(m["owl"], m["lamp"]), dist(m["owl"], m["lamp2"])) >= 3 &&
			coastSide(m["ship"]) && chain(m["lamp"], m["ship"], m["lamp2"]) &&
			v.Tone == 2
	case 24: // 引泉入田
		return m["spring"] == 1 &&
			m["pipe"] == 5 &&
			m["field"] == 9 &&
			v.Turns["pipe"]%2 == 0
	case 25: // 山脚的转弯
		return m["spring"] == 0 &&
			m["bend"] == 4 &&
			m["pipe"] == 5 &&
			m["field"] == 6 &&
			v.Turns["bend"] == 0 &&
			v.Turns["pipe"]%2 == 1
	case 26: // 一泉两田
		return m["spring"] == 1 &&
			m["cross"] == 5 &&
			m["pipe"] == 6 &&
			m["bend"] == 4 &&
			m["field"] == 7 &&
			m["veg"] == 8 &&
			v.Turns["cross"] == 0 &&
			v.Turns["pipe"]%2 == 1 &&
			v.Turns["bend"] == 1
	case 27: // 芦苇间的家
		return coastSide(m["pond"]) && chain(m["egret"], m["pond"], m["reed"]) &&
			near(m["owl"], m["reed"]) && dist(m["owl"], m["egret"]) >= 3
	case 28: // 两种岸线
		return chain(m["gull"], m["rock"], m["pond"], m["egret"]) &&
			coastSide(m["rock"]) && coastSide(m["egret"]) && near(m["pond"], m["reed"])
	case 29: // 入夜之前
		return chain(m["owl"], m["reed"], m["pond"], m["gull"]) &&
			near(m["gull"], m["lamp"]) && dist(m["owl"], m["lamp"]) >= 3 &&
			v.Tone == 1
	case 30: // 风从东边来
		return coastSide(m["red"]) && m["blue"] == m["red"]+1 && m["yellow"] == m["blue"]+1 &&
			v.Angle == 1
	case 31: // 给风让路
		return m["red"]+5 == m["blue"] && m["blue"]+5 == m["yellow"] &&
			min(dist(m["red"], m["fir"]), dist(m["blue"], m["fir"]), dist(m["yellow"], m["fir"])) >= 2
	case 32: // 金色港湾
		return near(m["red"], m["gate"]) && near(m["yellow"], m["gate"]) && row(m["blue"]) == 0 &&
			v.Angle == -1 && v.Tone == 1
	case 33: // 旧照片
		return heronOK() && shadeSeat() != -1 &&
			v.Tone == 1
	case 34: // 归来的朋友
		return coastSide(m["egret"]) && near(m["egret"], m["pond"]) &&
			near(m["bunny"], m["lily"]) && near(m["fox"], m["fir"]) &&
			chain(m["egret"], m["bunny"], m["fox"])
	case 35: // 灯塔下的约定
		return near(m["tower"], m["egret"]) && near(m["tower"], m["bunny"]) && near(m["tower"], m["fox"]) && near(m["tower"], m["mill"]) &&
			coastSide(m["egret"]) && v.Tone == 2
	case 36: // 珊瑚育幼园
		return chain(m["rock"], m["pink"], m["crab"], m["reed"]) &&
			coastSide(m["pink"]) && row(m["reed"]) == 1
	case 37: // 礁石避风处
		return near(m["pond"], m["stone"]) && near(m["pond"], m["rock"]) && row(m["rock"]) == row(m["stone"]) &&
			coastSide(m["crab"]) && near(m["pond"], m["crab"]) && dist(m["ship"], m["crab"]) >= 2
	case 38: // 潮间剪影
		return chain(m["egret"], m["pond"], m["ship"]) && coastSide(m["egret"]) && coastSide(m["ship"]) &&
			near(m["pink"], m["pond"]) && v.Tone == 1
	case 39: // 曲水上山
		return m["spring"] == 8 &&
			m["bend"] == 0 &&
			m["pipe"] == 4 &&
			m["field"] == 1 &&
			v.Turns["bend"] == 1 &&
			v.Turns["pipe"]%2 == 0
	case 40: // 一渠穿林
		return m["spring"] == 0 &&
			m["pipe"] == 1 &&
			m["bend"] == 2 &&
			m["field"] == 6 &&
			v.Turns["pipe"]%2 == 1 &&
			v.Turns["bend"] == 2
	case 41: // 山脚分流
		return m["spring"] == 9 &&
			m["cross"] == 5 &&
			m["bend"] == 4 &&
			m["pipe"] == 6 &&
			m["veg"] == 0 &&
			m["field"] == 7 &&
			v.Turns["cross"] == 2 &&
			v.Turns["bend"] == 0 &&
			v.Turns["pipe"]%2 == 1
	case 42: // 萤火舞台
		return chain(m["lamp"], m["bunny"], m["lamp2"]) && row(m["lamp"]) == row(m["lamp2"]) &&
			coastSide(m["owl"]) && dist(m["owl"], m["lamp2"]) >= 2 && v.Tone == 2
	case 43: // 林梢合唱
		return chain(m["fir"], m["owl"], m["oak"], m["fox"], m["gate"]) &&
			row(m["owl"]) == 0 && coastSide(m["gate"])
	case 44: // 谢幕钟声
		return near(m["lamp"], m["mill"]) && near(m["lamp2"], m["mill"]) && m["hog"] == m["mill"]+4 &&
			v.Angle == 1 && v.Tone == 2
	case 45: // 迎风入港
		return coastSide(m["red"]) && coastSide(m["blue"]) && chain(m["red"], m["gate"], m["blue"]) &&
			m["mill"] == m["gate"]-4
	case 46: // 丰收长桌
		return chain(m["bunny"], m["bread"], m["hamper"], m["fox"]) && row(m["bunny"]) == row(m["fox"]) &&
			coastSide(m["cow"]) && near(m["cow"], m["bread"])
	case 47: // 十六岛之约
		return near(m["tower"], m["gull"]) && near(m["tower"], m["bunny"]) && near(m["tower"], m["fox"]) && near(m["tower"], m["ship"]) &&
			coastSide(m["ship"]) && near(m["ship"], m["yellow"]) &&
			v.Angle == -1 && v.Tone == 1
	}
	return false
}
