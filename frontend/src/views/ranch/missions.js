// 海岛来信的局面只保存格子号及视角，旧照片不依赖玩家后来的摆法。
const lands = [
  ['灯塔花园', '灯塔边的白花开了，给远来的客人留个位置。', '碎石花径', 3, 1],
  ['北岸木桥', '小牛第一次过桥，别让它踩到菜地。', '北岸饮水池', 4, 3],
  ['风车烘焙屋', '海风把面包香吹到了树林里。', '露天面包房', 5, 2],
  ['玻璃温室', '把两种颜色种在一起，等一朵没见过的花。', '彩玻花房', 2, 5],
  ['潮汐池', '让海水进得来，也给小蟹留一块干地。', '潮汐石堤', 4, 3],
  ['林间木屋', '松鼠想沿着树冠回家，抬头还能望见海。', '树顶木屋', 5, 2],
  ['蜂蜜坡', '一条路给送货的人，一条路给采蜜的蜂。', '山坡蜂房', 3, 4],
  ['月光港', '让夜归的船看得清岸，也让鸟儿睡得着。', '引航灯列', 4, 3],
  ['雨水花园', '雨季快到了，把山泉引进两片田。', '分流水渠', 3, 4],
  ['候鸟湾', '新邻居要一片浅水，也要一丛芦苇。', '芦苇湿地', 2, 5],
  ['风帆节', '升起三种颜色的帆，等一阵顺风。', '彩帆泊位', 5, 2],
  ['归航灯塔', '回到第一片花田，邀请一路认识的朋友。', '归航纪念塔', 4, 3],
  ['珊瑚渔礁', '礁石之间藏着一片粉色的海底花园。', '珊瑚观景台', 3, 4],
  ['山泉梯田', '从泉眼到山脚，给每片田送一份清凉。', '梯田水车', 4, 3],
  ['星光剧场', '夜风吹亮一盏盏灯，舞台留给小动物。', '露天舞台', 3, 4],
  ['风屿庆典', '把十六座岛的故事讲给回港的朋友们。', '庆典码头', 5, 2],
]
const tiles = {
  tower: '灯塔',
  lily: '白花',
  fir: '青松',
  rose: '红花',
  sunflower: '黄花',
  pink: '粉花',
  oak: '橡树',
  hedge: '灌木',
  trail: '步道',
  gate: '木桥',
  cabin: '木屋',
  barn: '奶棚',
  pool: '水槽',
  cow: '小牛',
  post: '木栅',
  post2: '白栅',
  bread: '面包',
  hamper: '野餐篮',
  mill: '风车',
  rock: '礁石',
  stone: '白石',
  pond: '水池',
  crab: '小蟹',
  hive: '蜂箱',
  lamp: '暖灯',
  lamp2: '蓝灯',
  ship: '小船',
  spring: '泉眼',
  field: '麦田',
  veg: '菜田',
  reed: '芦苇',
  red: '红帆',
  blue: '蓝帆',
  yellow: '黄帆',
  egret: '白鹭',
  bunny: '小兔',
  owl: '夜枭',
  fox: '松鼠',
  bee: '蜜蜂',
  gull: '海鸥',
  hog: '刺猬',
  cross: '三通',
  pipe: '直渠',
  bend: '弯渠',
}
const squares = Array.from({ length: 12 }, (_, i) => i),
  row = (i) => Math.floor(i / 4),
  col = (i) => i % 4
const dist = (a, b) => Math.abs(row(a) - row(b)) + Math.abs(col(a) - col(b))
const near = (a, b) => dist(a, b) === 1
const coastSide = (i) => i >= 8
const chain = (...ns) => ns.every((v, i) => !i || near(v, ns[i - 1]))
const vacant = (m, f) => squares.find((i) => !Object.values(m).includes(i) && f(i))
function birdSeat(m) {
  return vacant(m, (i) => coastSide(i) && near(i, m.tower))
}
function shadeSeat(m) {
  return vacant(m, (i) => i !== birdSeat(m) && near(i, m.fir) && near(i, m.lily) && !near(i, m.tower))
}
const heronOK = (m) => coastSide(m.tower) && near(m.lily, m.tower) && birdSeat(m) != null
const notes = []
// 每题留一个可复现的参考摆法用于逐步提示，通关依据是实际条件。
function mail(title, goal, checks, reward, options = {}) {
  notes.push({ title, goal, checks, reward, ...options })
}
mail(
  '白鹭歇脚',
  { tower: 9, lily: 5, fir: 0 },
  (m) => [
    [coastSide(m.tower), '灯塔放到最下排的海岸'],
    [near(m.lily, m.tower), '白花紧挨灯塔'],
    [birdSeat(m) != null && coastSide(m.tower), '塔旁同排留一个空位'],
  ],
  (m) => ({ egret: birdSeat(m) }),
)
mail(
  '共用树荫',
  { tower: 9, lily: 5, fir: 0 },
  (m) => [
    [heronOK(m), '塔在海岸、紧挨白花，岸边留位'],
    [shadeSeat(m) != null, '松树和白花共用一格空地，远离塔和白鹭'],
  ],
  (m) => ({ egret: birdSeat(m), bunny: shadeSeat(m) }),
)
mail(
  '花园步道',
  { cabin: 1, trail: 5, gate: 9, lily: 4, rose: 6, fir: 3 },
  (m) => [
    [
      row(m.cabin) === 0 && coastSide(m.gate) && chain(m.cabin, m.trail, m.gate),
      '从上排木屋经步道直通海岸木桥',
    ],
    [near(m.lily, m.trail) && near(m.rose, m.trail), '步道两侧各一束花'],
    [vacant(m, (i) => near(i, m.fir) && near(i, m.rose)) != null, '红花和青松之间给刺猬留一格'],
  ],
  (m) => ({ hog: vacant(m, (i) => near(i, m.fir) && near(i, m.rose)) }),
)
mail('小牛喝水', { barn: 0, cow: 4, pool: 8, rose: 2 }, (m) => [
  [chain(m.barn, m.cow, m.pool), '奶棚、小牛、水槽依次相连'],
  [!near(m.cow, m.rose) && !near(m.pool, m.rose), '红花避开小牛和水槽'],
])
mail('菜地的出口', { veg: 1, post: 0, post2: 2, cow: 7, bunny: 5 }, (m) => [
  [near(m.post, m.veg) && near(m.post2, m.veg), '两段栅栏分别靠着菜地'],
  [near(m.bunny, m.veg) && !near(m.bunny, m.cow), '兔子在菜地旁，别挨着小牛'],
  [dist(m.veg, m.cow) >= 3, '小牛离菜地至少三格'],
])
mail(
  '桥头全景',
  { barn: 4, cabin: 6, gate: 9 },
  (m, v) => [
    [row(m.cabin) === row(m.barn) && Math.abs(col(m.barn) - col(m.cabin)) === 2, '两座屋顶同排，正中空一格'],
    [coastSide(m.gate) && 2 * (m.gate - 4) === m.barn + m.cabin, '木桥在中间空位的正下方'],
    [v.angle === 0, '回到正面，拍下桥头'],
  ],
  null,
  { camera: 0 },
)
mail(
  '麦香出炉',
  { field: 4, mill: 5, bread: 6 },
  (m, v) => [
    [chain(m.field, m.mill, m.bread), '麦田、风车、面包依次紧挨'],
    [v.recipe === 1, '用这份麦子烤面包'],
  ],
  (m) => ({ bunny: vacant(m, (i) => near(i, m.bread)) }),
  { recipe: 1 },
)
mail(
  '林间午餐',
  { fir: 0, hamper: 1, lily: 2, mill: 10 },
  (m, v) => [
    [chain(m.fir, m.hamper, m.lily), '篮子放在松树和白花之间'],
    [dist(m.mill, m.hamper) >= 3, '篮子离风车至少三格'],
    [v.recipe === 2, '把麦子做成野餐篮'],
  ],
  (m) => ({ fox: vacant(m, (i) => near(i, m.fir)) }),
  { recipe: 2 },
)
mail(
  '两桌客人',
  { mill: 5, bread: 4, hamper: 6, oak: 7 },
  (m, v) => [
    [chain(m.bread, m.mill, m.hamper, m.oak), '面包、风车、篮子、橡树相连'],
    [!near(m.bread, m.oak), '面包远离橡树'],
    [v.recipe === 3, '一份麦子分成两小份'],
  ],
  (m) => ({ bunny: vacant(m, (i) => near(i, m.bread)), fox: vacant(m, (i) => near(i, m.oak)) }),
  { recipe: 3 },
)
mail(
  '胭脂色',
  { lily: 4, rose: 5, pool: 6 },
  (m) => [
    [near(m.lily, m.rose), '白花与红花相邻，培育粉花'],
    [near(m.pool, m.rose), '水槽靠近红花'],
  ],
  (m) => ({ pink: vacant(m, (i) => near(i, m.lily)) }),
)
mail(
  '一米阳光',
  { rose: 5, sunflower: 6, fir: 0, pool: 9 },
  (m) => [
    [near(m.rose, m.sunflower) && row(m.sunflower) === 1, '红花紧挨中排的黄花'],
    [dist(m.fir, m.sunflower) >= 3, '青松和黄花相距至少三格'],
    [near(m.rose, m.pool), '水槽靠近红花'],
  ],
  (m) => ({ lily: vacant(m, (i) => near(i, m.sunflower)) }),
)
mail(
  '玻璃花窗',
  { lily: 1, pink: 5, rose: 9, pool: 6 },
  (m) => [
    [
      row(m.lily) === 0 && coastSide(m.rose) && chain(m.lily, m.pink, m.rose),
      '白、粉、红三色花从上往下排成列',
    ],
    [near(m.pool, m.pink), '粉花旁放水槽'],
  ],
  (m) => ({ bee: vacant(m, (i) => near(i, m.rose)) }),
)
mail('潮水小径', { pond: 5, rock: 4, stone: 6, crab: 0 }, (m) => [
  [
    row(m.pond) === 1 && chain(m.rock, m.pond, m.stone) && row(m.stone) === row(m.rock) && row(m.rock) === 1,
    '两块石头分列中排水池两侧',
  ],
  [!Object.values(m).includes(m.pond + 4), '水池下方空着，连通海水'],
  [near(m.crab, m.rock) && row(m.crab) === 0, '小蟹停在上排的礁石旁'],
])
mail('小蟹晒背', { pond: 9, crab: 2, stone: 6, rock: 8 }, (m) => [
  [coastSide(m.pond) && near(m.pond, m.rock), '水池靠海并紧挨礁石'],
  [near(m.stone, m.crab) && dist(m.crab, m.pond) >= 3, '小蟹靠着白石，离水池至少三格'],
])
mail('退潮的礼物', { rock: 4, pond: 5, stone: 9, crab: 0, reed: 6 }, (m) => [
  [chain(m.rock, m.pond, m.reed), '水池紧挨礁石和芦苇'],
  [coastSide(m.stone) && near(m.stone, m.pond), '岸边白石紧挨水池'],
  [near(m.crab, m.rock) && !near(m.crab, m.pond), '蟹靠礁石，不贴水池'],
])
mail(
  '树梢回家',
  { fir: 4, oak: 5, cabin: 6 },
  (m) => [
    [chain(m.fir, m.oak, m.cabin), '从松树跳到橡树，再到木屋'],
    [!near(m.fir, m.cabin) && row(m.cabin) === 1, '木屋在中排，别紧挨青松'],
  ],
  (m) => ({ fox: vacant(m, (i) => near(i, m.fir)) }),
)
mail('海景窗', { cabin: 1, fir: 0, oak: 2, hedge: 4 }, (m) => [
  [row(m.cabin) === 0 && near(m.cabin, m.fir) && near(m.cabin, m.oak), '上排木屋挨着两棵树'],
  [Object.values(m).filter((i) => col(i) === col(m.cabin)).length === 1, '木屋正下方一整列留空'],
  [near(m.hedge, m.fir), '松树旁种灌木'],
])
mail('松果快递', { fox: 0, fir: 4, oak: 5, cabin: 9, hedge: 8 }, (m) => [
  [chain(m.fox, m.fir, m.oak, m.cabin), '松鼠、青松、橡树、木屋依次相连'],
  [near(m.hedge, m.fir) && near(m.hedge, m.cabin), '灌木同时挨着青松和木屋'],
])
mail(
  '第一罐蜂蜜',
  { hive: 5, rose: 1, lily: 6, barn: 8 },
  (m) => [
    [near(m.hive, m.rose) && near(m.hive, m.lily), '蜂箱旁种两色花'],
    [dist(m.hive, m.barn) >= 2, '蜂箱不挨奶棚'],
  ],
  (m) => ({ bee: vacant(m, (i) => near(i, m.hive)) }),
)
mail('绕道送货', { gate: 9, trail: 5, barn: 1, hive: 7, rose: 6 }, (m) => [
  [chain(m.gate, m.trail, m.barn) && coastSide(m.gate), '海边木桥经步道通奶棚'],
  [
    chain(m.trail, m.rose, m.hive) && !near(m.hive, m.barn) && !near(m.hive, m.gate),
    '红花隔开蜂箱和步道，蜂箱避开桥与奶棚',
  ],
])
mail('花蜜接力', { hive: 5, sunflower: 4, rose: 6, lily: 7, bee: 2 }, (m) => [
  [chain(m.sunflower, m.hive, m.rose, m.lily), '黄花、蜂箱、红花、白花依次相连'],
  [near(m.bee, m.rose) && !near(m.bee, m.hive), '蜜蜂在红花边，别挨蜂箱'],
])
mail(
  '一盏引航灯',
  { lamp: 5, ship: 9, owl: 3 },
  (m, v) => [
    [coastSide(m.ship) && near(m.ship, m.lamp), '船在海岸，灯在船旁'],
    [dist(m.owl, m.lamp) >= 3, '夜枭离灯至少三格'],
    [v.tone === 2, '切到月夜点亮港口'],
  ],
  null,
  { tone: 2 },
)
mail(
  '夜航的两岸',
  { lamp: 4, lamp2: 6, gate: 5, ship: 9 },
  (m, v) => [
    [near(m.lamp, m.gate) && near(m.lamp2, m.gate) && row(m.lamp) === row(m.lamp2), '两盏灯分列桥的左右'],
    [m.ship === m.gate + 4 && coastSide(m.ship), '船在桥正下方靠岸'],
    [v.tone === 2, '换成月夜'],
  ],
  null,
  { tone: 2 },
)
mail(
  '给夜枭留暗处',
  { owl: 0, fir: 1, lamp: 9, lamp2: 11, ship: 10 },
  (m, v) => [
    [
      near(m.owl, m.fir) && Math.min(dist(m.owl, m.lamp), dist(m.owl, m.lamp2)) >= 3,
      '夜枭靠树，离两灯至少三格',
    ],
    [coastSide(m.ship) && chain(m.lamp, m.ship, m.lamp2), '岸上小船紧挨两盏灯'],
    [v.tone === 2, '切到月夜'],
  ],
  null,
  { tone: 2 },
)
// 水渠按北、东、南、西四个接口旋转；从泉眼沿连通的口实际遍历。
const openings = {
  spring: [0, 1, 2, 3],
  cross: [0, 1, 3],
  pipe: [0, 2],
  bend: [0, 1],
  field: [0, 1, 2, 3],
  veg: [0, 1, 2, 3],
}
const pipes = ['cross', 'pipe', 'bend']
function wet(m, v) {
  const entries = Object.keys(m),
    flow = new Set(['spring'])
  const has = (k, d) => openings[k].includes((d + 4 - (v.turns[k] || 0)) % 4)
  for (const k of flow) {
    if (k === 'field' || k === 'veg') continue
    for (let d = 0; d < 4; d++) {
      const n = m[k] + [-4, 1, 4, -1][d],
        next = entries.find((a) => m[a] === n)
      if (next && near(n, m[k]) && has(k, d) && has(next, (d + 2) % 4)) flow.add(next)
    }
  }
  return flow
}
function irrigation(m, v) {
  const w = wet(m, v)
  return [
    [
      Object.keys(m)
        .filter((k) => pipes.includes(k))
        .every((k) => w.has(k)),
      '每段渠都有水，点已选水渠旋转',
    ],
    [w.has('field') && (!('veg' in m) || w.has('veg')), '泉水流到每片田地'],
  ]
}
mail('引泉入田', { spring: 1, pipe: 5, field: 9 }, irrigation, null, { turns: { pipe: 0 }, fixed: true })
mail('山脚的转弯', { spring: 0, bend: 4, pipe: 5, field: 6 }, irrigation, null, {
  turns: { bend: 0, pipe: 1 },
  fixed: true,
})
mail('一泉两田', { spring: 1, cross: 5, pipe: 6, bend: 4, field: 7, veg: 8 }, irrigation, null, {
  turns: { cross: 0, pipe: 1, bend: 1 },
  fixed: true,
})
mail('芦苇间的家', { pond: 9, reed: 5, egret: 8, owl: 1 }, (m) => [
  [coastSide(m.pond) && chain(m.egret, m.pond, m.reed), '白鹭、海边水池、芦苇紧连'],
  [near(m.owl, m.reed) && dist(m.owl, m.egret) >= 3, '夜枭藏在芦苇旁，离白鹭至少三格'],
])
mail('两种岸线', { rock: 8, pond: 9, reed: 5, gull: 4, egret: 10 }, (m) => [
  [chain(m.gull, m.rock, m.pond, m.egret), '海鸥、礁石、水池、白鹭相连'],
  [coastSide(m.rock) && coastSide(m.egret) && near(m.pond, m.reed), '礁石和白鹭靠海，水池旁有芦苇'],
])
mail(
  '入夜之前',
  { owl: 0, reed: 4, pond: 5, gull: 9, lamp: 10 },
  (m, v) => [
    [chain(m.owl, m.reed, m.pond, m.gull), '夜枭、芦苇、水池、海鸥依次相连'],
    [near(m.gull, m.lamp) && dist(m.owl, m.lamp) >= 3, '海鸥挨灯，夜枭离灯至少三格'],
    [v.tone === 1, '在晚霞里合影'],
  ],
  null,
  { tone: 1 },
)
mail(
  '风从东边来',
  { red: 8, blue: 9, yellow: 10 },
  (m, v) => [
    [coastSide(m.red) && m.blue === m.red + 1 && m.yellow === m.blue + 1, '海岸从左至右紧排红、蓝、黄帆'],
    [v.angle === 1, '镜头向右转一档，三帆入镜'],
  ],
  null,
  { camera: 1 },
)
mail('给风让路', { red: 0, blue: 5, yellow: 10, fir: 3 }, (m) => [
  [m.red + 5 === m.blue && m.blue + 5 === m.yellow, '红、蓝、黄从左上到右下排成斜线'],
  [Math.min(...[m.red, m.blue, m.yellow].map((i) => dist(i, m.fir))) >= 2, '松树不要紧挨任一面帆'],
])
mail(
  '金色港湾',
  { red: 4, blue: 2, yellow: 9, gate: 5 },
  (m, v) => [
    [near(m.red, m.gate) && near(m.yellow, m.gate) && row(m.blue) === 0, '蓝帆在上排，红帆与黄帆靠木桥'],
    [v.angle === -1 && v.tone === 1, '镜头向左一档，等一片晚霞'],
  ],
  null,
  { camera: -1, tone: 1 },
)
mail(
  '旧照片',
  { tower: 9, lily: 5, fir: 0 },
  (m, v) => [
    [heronOK(m) && shadeSeat(m) != null, '重现塔边白鹭与树下小兔的花园'],
    [v.tone === 1, '把花园留在晚霞里'],
  ],
  (m) => ({ egret: birdSeat(m), bunny: shadeSeat(m) }),
  { tone: 1 },
)
mail('归来的朋友', { egret: 9, bunny: 5, fox: 1, fir: 2, lily: 4, pond: 8 }, (m) => [
  [coastSide(m.egret) && near(m.egret, m.pond), '白鹭靠海，旁边留水池'],
  [near(m.bunny, m.lily) && near(m.fox, m.fir), '小兔挨白花，松鼠挨青松'],
  [chain(m.egret, m.bunny, m.fox), '小兔把白鹭和松鼠连在一起'],
])
mail(
  '灯塔下的约定',
  { tower: 5, egret: 9, bunny: 4, fox: 6, mill: 1 },
  (m, v) => [
    [['egret', 'bunny', 'fox', 'mill'].every((k) => near(m.tower, m[k])), '三位老朋友和风车围在灯塔四周'],
    [coastSide(m.egret) && v.tone === 2, '白鹭靠海，点亮月夜的灯塔'],
  ],
  null,
  { tone: 2 },
)

mail('珊瑚育幼园', { rock: 8, pink: 9, crab: 10, reed: 6 }, (m) => [
  [chain(m.rock, m.pink, m.crab, m.reed), '礁石、粉花、小蟹和芦苇依次相连'],
  [coastSide(m.pink) && row(m.reed) === 1, '粉花靠海，芦苇在中排'],
])
mail('礁石避风处', { pond: 5, stone: 4, rock: 6, crab: 9, ship: 11 }, (m) => [
  [near(m.pond, m.stone) && near(m.pond, m.rock) && row(m.rock) === row(m.stone), '两块石头分列池塘左右'],
  [coastSide(m.crab) && near(m.pond, m.crab) && dist(m.ship, m.crab) >= 2, '小蟹在岸边靠水池，避开小船'],
])
mail(
  '潮间剪影',
  { egret: 8, ship: 10, pink: 5, pond: 9 },
  (m, v) => [
    [
      chain(m.egret, m.pond, m.ship) && coastSide(m.egret) && coastSide(m.ship),
      '白鹭和船在岸边，隔着一格水池',
    ],
    [near(m.pink, m.pond) && v.tone === 1, '粉花靠着水池，换成晚霞'],
  ],
  null,
  { tone: 1 },
)
mail('曲水上山', { spring: 8, bend: 0, pipe: 4, field: 1 }, irrigation, null, {
  turns: { bend: 1, pipe: 0 },
  fixed: true,
})
mail('一渠穿林', { spring: 0, pipe: 1, bend: 2, field: 6 }, irrigation, null, {
  turns: { pipe: 1, bend: 2 },
  fixed: true,
})
mail('山脚分流', { spring: 9, cross: 5, bend: 4, pipe: 6, veg: 0, field: 7 }, irrigation, null, {
  turns: { cross: 2, bend: 0, pipe: 1 },
  fixed: true,
})
mail(
  '萤火舞台',
  { lamp: 4, lamp2: 6, bunny: 5, owl: 11 },
  (m, v) => [
    [chain(m.lamp, m.bunny, m.lamp2) && row(m.lamp) === row(m.lamp2), '小兔站在两盏灯中间，同排演出'],
    [coastSide(m.owl) && dist(m.owl, m.lamp2) >= 2 && v.tone === 2, '夜枭靠海，避开蓝灯，换成月夜'],
  ],
  null,
  { tone: 2 },
)
mail('林梢合唱', { fir: 0, owl: 1, oak: 2, fox: 6, gate: 10 }, (m) => [
  [chain(m.fir, m.owl, m.oak, m.fox, m.gate), '青松、夜枭、橡树、松鼠和木桥依次相连'],
  [row(m.owl) === 0 && coastSide(m.gate), '夜枭在最上排，桥架在岸边'],
])
mail(
  '谢幕钟声',
  { lamp: 4, lamp2: 6, mill: 5, hog: 9 },
  (m, v) => [
    [near(m.lamp, m.mill) && near(m.lamp2, m.mill) && m.hog === m.mill + 4, '风车紧挨两灯，刺猬在风车正下方'],
    [v.angle === 1 && v.tone === 2, '月夜，镜头向右一档'],
  ],
  null,
  { camera: 1, tone: 2 },
)
mail('迎风入港', { red: 8, blue: 10, gate: 9, mill: 5 }, (m) => [
  [coastSide(m.red) && coastSide(m.blue) && chain(m.red, m.gate, m.blue), '红蓝帆分列岸边木桥两旁'],
  [m.mill === m.gate - 4, '风车在桥正上方'],
])
mail('丰收长桌', { bread: 5, hamper: 6, bunny: 4, fox: 7, cow: 9 }, (m) => [
  [
    chain(m.bunny, m.bread, m.hamper, m.fox) && row(m.bunny) === row(m.fox),
    '同排依次摆小兔、面包、野餐篮、松鼠',
  ],
  [coastSide(m.cow) && near(m.cow, m.bread), '小牛靠海，也挨着面包'],
])
mail(
  '十六岛之约',
  { tower: 5, gull: 1, bunny: 4, fox: 6, ship: 9, yellow: 10 },
  (m, v) => [
    [['gull', 'bunny', 'fox', 'ship'].every((k) => near(m.tower, m[k])), '海鸥、小兔、松鼠和小船围住灯塔'],
    [coastSide(m.ship) && near(m.ship, m.yellow), '小船靠海，黄帆紧邻'],
    [v.angle === -1 && v.tone === 1, '晚霞，镜头向左一档'],
  ],
  null,
  { tone: 1, camera: -1 },
)
export { lands, tiles, notes, wet, vacant, pipes, openings, squares, row, col }
