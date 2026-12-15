import { apiClient } from '@/api/client'
import { extractApiErrorMessage } from '@/utils/apiError'
import { world } from './ocean-world'
import { mapTop } from './miniatures'
import { lands, tiles, notes, wet, vacant, pipes, openings, squares, row, col } from './missions'
import icons from './icons.json'
import homeIsland from './home-island.webp'
import style from './farm.css?inline'
import markup from './farm.html?raw'

// Keep the canvas and the game's CSS isolated from the rest of the SPA.
export function mountFarm(host, initial, navigate, signal) {
  const root = host.attachShadow({ mode: 'open' })
  root.innerHTML = '<style>' + style + '</style>' + markup
  const images = icons
  let s, goods, rules, version, shopVersion, stamp
  let pending = false,
    fishMode = false,
    alarm,
    activeBox = '',
    quiet = false
  const drafts = {}
  const day = () => Math.floor(s.t / 24),
    wk = () => s.week,
    weekUsed = () => s.half
  function receive(v) {
    ({ s, goods, rules, version, shopVersion } = v)
    s.due.milk ??= Infinity
    s.flags = s.bakes >= 3 || Object.keys(s.fish).length >= 3
    s.journal.drafts = drafts
    stamp = performance.now()
  }
  receive(initial)
  const $ = (id) => root.getElementById(id),
    box = $('box'),
    esc = (x) =>
      String(x).replace(
        /[&<>"']/g,
        (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c],
      )
  const icon = (key, cls = 'ico') => '<img class="' + cls + '" alt="" src="' + images[key] + '">'
  const btn = (action, label, cls = 'btn', disabled = false) =>
    '<button type="button" data-do="' +
    action +
    '" class="' +
    cls +
    '" ' +
    (disabled ? 'disabled' : '') +
    '>' +
    label +
    '</button>'
  const prod = (img, name, desc, control = '') =>
    '<div class="prod">' +
    icon(img) +
    '<div class="text"><h3>' +
    name +
    '</h3><p>' +
    desc +
    '</p></div>' +
    control +
    '</div>'
  const note = (s, green = false) => '<div class="note ' + (green ? 'good' : '') + '">' + s + '</div>'
  function openBox(title, body) {
    activeBox = title
    box.innerHTML =
      '<div class="title"><h2 id="title">' + title + '</h2>' + btn('close', '×', 'close') + '</div>' + body
    box.querySelector('.close').ariaLabel = '关闭'
    if (!box.open) box.showModal()
    w?.live(false)
    box.scrollTop = 0
  }
  let timer
  function msg(s) {
    clearTimeout(timer)
    $('notice').textContent = s
    timer = setTimeout(() => ($('notice').textContent = ''), 2300)
  }

  const names = { wheat: '麦子', egg: '鸡蛋', milk: '牛奶' }
  const count = { wheat: 2, egg: 2, milk: 1 }
  const ready = (k) => s.due[k] <= s.t
  const full = (k) => s.items[k] + count[k] > 12
  function tick() {
    const now = performance.now()
    s.t += (now - stamp) / 3600000
    stamp = now
  }
  const pad = (n) => String(n).padStart(2, '0')
  const time = (t) =>
    '第 ' + (Math.floor(t / 24) + 1) + ' 天 ' + pad(Math.floor(t % 24)) + ':' + pad(Math.floor(t * 60) % 60)
  function left(due) {
    const sec = Math.max(0, Math.ceil((due - s.t) * 3600 - 1e-6))
    if (sec === 0) return '可领取'
    if (sec <= 300) return Math.floor(sec / 60) + ':' + pad(sec % 60)
    if (sec < 3600) return Math.ceil(sec / 60) + ' 分'
    return (
      Math.floor(sec / 3600) + ' 时' + (Math.floor((sec % 3600) / 60) || '') + (sec % 3600 >= 60 ? ' 分' : '')
    )
  }
  const pair = () => s.items.egg >= 2 && s.items.wheat >= 1
  let light = null,
    anchors = {},
    saveMode = matchMedia('(prefers-reduced-motion: reduce)').matches,
    photo = false
  const phase = () => light ?? (s.t % 24 < 6 || s.t % 24 >= 20 ? 2 : s.t % 24 >= 16 ? 1 : 0)
  const vector = (d) =>
    '<svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="' +
    d +
    '"/></svg>'
  const art = {
    photo: 'M3 7h4l2-3h6l2 3h4v13H3z M16 13a4 4 0 1 1-8 0 4 4 0 0 1 8 0',
    menu: 'M4 6h16M4 12h16M4 18h11',
    focus: 'M3 9V4h5m8 0h5v5m0 6v5h-5m-8 0H3v-5M15 12a3 3 0 1 0-6 0 3 3 0 0 0 6 0',
    plus: 'M5 12h14M12 5v14',
    minus: 'M5 12h14',
    sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 0 1 10 0 M12 1v2m0 18v2M1 12h2m18 0h2M4 4l1.5 1.5m13 13L20 20M4 20l1.5-1.5m13-13L20 4',
    dusk: 'M2 16h20M5 20h14M6 16a6 6 0 1 1 12 0M12 3v3M3 7l2 2m14 0 2-2',
    moon: 'M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z',
    save: 'M12 3v13m-5-5 5 5 5-5M4 16v5h16v-5',
    wait: 'M3 5v14l9-7zm10 0v14l9-7z',
    day: 'M3 12h17m-6-6 6 6-6 6',
  }
  const pen = (k) => vector(art[k])
  for (const a of ['photo', 'menu', 'save']) {
    const el = root.querySelector('[data-do="' + a + '"]')
    el.innerHTML = pen(a) + el.textContent
  }
  function locate(points) {
    if (journey) {
      anchors = points
      locateGarden(points)
      return
    }
    if (hunting) starPos(points)
    placeGuide(points)
    anchors = points
    const seen = [],
      small = innerWidth < 680
    const w = innerWidth,
      h = innerHeight
    for (const node of $('spots').children) {
      const key = node.dataset.do,
        p = points[key]
      if (!p) continue
      let x = (p[0] * w) / 100,
        y = (p[1] * h) / 100 - (small ? 20 : 24)
      if (key === 'egg') {
        x -= small ? 18 : 24
        y -= small ? 3 : 5
      }
      if (key === 'mill') {
        x += small ? 17 : 91
        y += small ? 4 : 18
      }
      if (key === 'wheat') {
        x -= small ? 1 : 3
        y += small ? 7 : 9
      }
      if (key === 'orders' || key === 'harbor') {
        x += small ? 22 : 42
        y += small ? 20 : 23
      }
      if (key === 'land' || key === 'milk') x += small ? 13 : 25
      const width = small
        ? key === 'mill' || key === 'harbor'
          ? 82
          : node.classList.contains('tiny')
            ? 74
            : 46
        : node.classList.contains('tiny')
          ? 58
          : 89
      if (x < width / 2 || x > w - width / 2 || y < 50 || y > h - (small ? 144 : 88)) {
        node.hidden = true
        continue
      }
      for (const r of seen)
        if (Math.abs(x - r.x) < (width + r.width) / 2 + 3 && Math.abs(y - r.y) < 47) y = r.y + 47
      node.hidden = y > h - (small ? 126 : 72)
      if (!node.hidden) {
        seen.push({ x, y, width })
        node.style.left = x + 'px'
        node.style.top = y + 'px'
      }
    }
  }
  let hunting = false,
    practice = false,
    drift = 0,
    picked = 0
  function showTide() {
    const n = [1, 2, 4].filter((b) => picked & b).length
    $('trail').innerHTML =
      '<strong>退潮寻宝　' +
      n +
      ' / 3</strong><small>' +
      (n === 3
        ? practice
          ? '练习完成 · 随时可以再试一次'
          : '找到全部海星 · 鱼饵 +1'
        : w
          ? '拖动小岛，点橙色海星。转到另一面找一找。'
          : '在沙滩上找出三颗橙色海星。') +
      '</small><div class="rowB">' +
      (n === 3 ? btn('hunt', '再找一轮', 'line') : w ? btn('turn', '转动小岛', 'line') : '') +
      btn('isle', '回岛') +
      '</div>'
  }
  function starPos(pts) {
    const flatPos = [
      [25, 67],
      [77, 61],
      [44, 82],
      [16, 52],
      [72, 73],
      [33, 74],
    ]
    for (const el of $('stars').children) {
      const i = +el.dataset.do.split(':')[1],
        p = w ? pts['star' + i] : flatPos[(i * 2 + Math.floor(drift * 3)) % 6]
      el.hidden = !hunting || !!(picked & (1 << i)) || !p || p[0] < 0 || p[0] > 100 || p[1] < 0 || p[1] > 100
      if (!el.hidden) {
        el.style.left = p[0] + '%'
        el.style.top = p[1] + '%'
      }
    }
  }
  function tide(a, i) {
    if (a === 'hunt') {
      $('notice').textContent = ''
      box.close()
      hunting = true
      practice = s.tideEnd > s.t
      picked = 0
      drift = Math.random() * 2.09
      $('play').hidden = true
      $('trail').hidden = false
      $('stars').innerHTML = [0, 1, 2]
        .map(
          (j) => '<button aria-label="海星 ' + (j + 1) + '" class="star" data-do="find:' + j + '"></button>',
        )
        .join('')
      w?.aim(-0.18, 0.66, 0.89)
      showTide()
    }
    if (!hunting) return
    if (a === 'find' && !(picked & (1 << i))) {
      picked |= 1 << i
      showTide()
    }
    if (a === 'turn') w?.move(1.3, 0, 1)
    if (a === 'isle') {
      hunting = false
      $('play').hidden = false
      $('trail').hidden = true
      $('stars').replaceChildren()
      w?.aim()
    }
  }

  const routes = [
    ['灯塔试航', '3 分钟', '带回桥板与灯塔，扩出东岸'],
    ['松木湾', '2 小时', '木料 ×1 · 用于搭建牛舍'],
    ['花种岛', '8 小时', '花种 ×1 · 用于种植牧草'],
  ]
  const ovenDone = () => s.oven && s.oven.end <= s.t
  const returned = () => s.trip && s.trip.end <= s.t
  const clocked = (end) => '<b data-due="' + end + '">' + left(end) + '</b>'
  const seen = (k) => s.bakes >= (k === 'rabbit' ? 1 : 2)
  function progress() {
    if (returned()) return ['harbor', '探险船已到港，去接船']
    if (ovenDone()) return ['mill', '面包出炉了，去招待访客']
    if (s.done < 2 && (pair() || s.items.milk)) return ['orders', '货已备齐，装船交单']
    if (s.done < 2 && ready('wheat') && !full('wheat')) return ['wheat', '收下这片金黄的麦子']
    if (s.done < 2 && ready('egg') && !full('egg')) return ['egg', '去鸡舍收鸡蛋']
    if (!s.cape && !s.trip && s.total >= 2) return ['harbor', '开启 3 分钟灯塔试航']
    if (s.done >= 2 && s.cape && s.total >= 6 && !s.trip && s.launchDay !== day())
      return ['harbor', '选一条航线去探险']
    if (!s.cow && s.wood >= 2 && s.seeds >= 1) return ['harbor', '材料够了，建造奶牛场']
    if (pair() || s.items.milk) return ['orders', '还有余货，可继续交单赚积分']
    if (
      (ready('wheat') && !full('wheat')) ||
      (ready('egg') && !full('egg')) ||
      (s.cow && ready('milk') && !full('milk'))
    )
      return ['gather', '一键收下成熟的农产']
    if (!s.oven && s.items.wheat > 0) return ['mill', s.bakes ? '再烤一炉面包' : '麦子有余，烤第一炉面包']
    if (s.cape && book().level < lands.length) {
      const n = book().level
      if (!access(n)) return ['map', (gateReady(n) ? '解锁' : '查看开岛任务 · ') + lands[n][0]]
      if (canBuild(n)) return ['map', '建成地标 · ' + lands[n][2]]
      if (stamps(n) < 2) return ['map', '去群岛看看新来信']
    }
    if (!(s.tideEnd > s.t)) return ['harbor', '转动小岛，找齐三颗海星']
    if (s.trip || s.oven) return ['fish', '等候时去码头钓鱼']
    return ['fish', '来钓一条新鱼吧']
  }
  const hint = () => progress()[1]
  function scene() {
    return {
      destination: viewIsland(),
      hunt: hunting,
      picked,
      drift,
      phase: phase(),
      cow: s.cow,
      bot: s.until > s.t,
      egg: ready('egg'),
      wheat: ready('wheat'),
      milk: ready('milk'),
      cape: s.cape,
      rabbit: seen('rabbit'),
      egret: seen('egret'),
      bread: !!ovenDone(),
      fishing: fishMode,
      flags: s.flags,
      atSea: !!s.trip && !returned(),
    }
  }
  function mill() {
    const g = s.oven,
      fast = s.bakes === 0
    const which = fast ? '小兔' : !seen('egret') ? '白鹭' : '两位老朋友'
    openBox(
      '海风磨坊',
      crewCard(2, g ? '一闻到烤麦子的香气，我就知道你回来了。' : '多余的麦子给我吧，我把朋友们叫来野餐。') +
        inv() +
        (g
          ? prod(
              'bread',
              g.who + '的麦香包',
              ovenDone() ? '新鲜出炉，带去野餐吧。' : '出炉还要 ' + clocked(g.end),
              btn('serve', '端上桌', 'btn', !ovenDone()),
            )
          : prod(
              'bread',
              fast ? '第一炉麦香包' : '海风野餐包',
              '麦子 ×1 · ' + (fast ? '1 分钟' : bakingTime()) + ' · 邀请' + which,
              btn('bake', s.items.wheat ? '开始烘烤' : '先收麦', 'btn', !s.items.wheat),
            )) +
        note(
          '已款待 ' +
            s.bakes +
            ' 次。第一次小兔来访，第二次邀请白鹭，第三次挂上野餐彩旗。每炉还送一份鱼饵，钓鱼更容易。',
        ) +
        (s.bakes && !s.cape ? note('白鹭会等东岸灯塔建好再落脚。') : '') +
        btn('fish', '去钓鱼', 'line'),
    )
  }

  function harbor() {
    const t = s.trip
    const can = s.done >= 2 && s.total >= 6 && s.launchDay !== day()
    const port = t
      ? prod(
          'skiff',
          routes[t.i][0],
          (returned() ? '已经靠岸 · ' : '到港还需 ' + clocked(t.end) + '<br>') + routes[t.i][2],
          btn('claim', returned() ? '接船' : '航行中', 'btn', !returned()),
        )
      : !s.cape
        ? prod(
            'light',
            '主岛灯塔试航',
            '累计交单 ' + Math.min(2, s.total) + '/2 · 航程 3 分钟，接船后解锁第 1 岛「灯塔花园」。',
            s.total >= 2 ? btn('sail:0', '出发') : btn('orders', '先交 ' + (2 - s.total) + ' 单'),
          )
        : !can
          ? note(
              s.launchDay === day()
                ? '今天已远航，明天还有新的航线。'
                : s.total < 6
                  ? '已交 ' + s.total + ' / 6 单。累计 6 单开启远航。'
                  : '交完今天的两单，就能派船。',
            )
          : [1, 2]
              .map((i) =>
                prod(
                  i === 1 ? 'pine' : 'flower',
                  routes[i][0],
                  cruise(i) + ' 小时 · ' + routes[i][2],
                  btn('sail:' + i, '启航'),
                ),
              )
              .join('')
    const built = s.cow ? '奶牛已入住' : s.wood >= 2 && s.seeds >= 1 ? '用材料建造' : '还缺材料'
    openBox(
      '风屿码头',
      port +
        routeHint() +
        prod(
          'cow',
          '海风奶牛场',
          '木料 ' + s.wood + ' / 2　花种 ' + s.seeds + ' / 1<br>也可以到商店用积分直接扩建。',
          btn('construct', built, 'line', s.cow || s.wood < 2 || s.seeds < 1),
        ) +
        prod(
          'star',
          '退潮寻宝',
          s.tideEnd > s.t
            ? '下次奖励还要 ' + clocked(s.tideEnd) + '，可随时练习。'
            : '找齐 3 颗海星得 1 份鱼饵，每 ' + rules.tide + ' 小时刷新。',
          btn('hunt', '找海星', 'line'),
        ) +
        note('已完成 ' + s.voyages + ' 趟远航。每天可派 1 趟，船货一直保留。送货另有小船。') +
        '<div class="rowB">' +
        btn('orders', '查看订单', 'line') +
        btn('fish', '去钓鱼') +
        '</div>',
    )
  }
  let journey = null,
    region = 0
  const book = () => s.journal
  const stamps = (n) => [0, 1, 2].filter((i) => book().photos[3 * n + i]).length
  const lastOpen = () => (s.cape ? book().entered : -1)
  const access = (n) => n >= 0 && n <= lastOpen()
  const seasonCount = () => (book().level === lands.length ? wk() - book().finished + 1 : 0)
  const baseLetter = (id) => (id < notes.length ? id : ((id - notes.length) * 7) % notes.length)
  const caughtAt = (t) => fishNames.slice(t * 3, t * 3 + 3).some((k) => s.fish[k])
  const shotAt = (t) =>
    !!(book().lightBits & (1 << t)) || Object.values(book().photos).some((p) => p.v.tone === t)
  const gates = [
    ['主岛交单', 2, () => s.total, 'trial'],
    ['用牛奶给咖啡馆交一单', 1, () => s.dairyOrders || 0, 'orders'],
    ['在磨坊烤面包并款待访客', 2, () => s.bakes, 'mill'],
    ['拍下灯塔花园的「花园步道」', 1, () => +!!book().photos[2], 2],
    ['在退潮寻宝中找齐三颗海星', 1, () => +!!s.tideEnd, 'hunt'],
    ['交付木料搭树屋（扣 2 木）', 2, () => s.wood, 'harbor'],
    ['捐出麦子做蜂蜜饼（扣 3 麦）', 3, () => s.items.wheat, 'bag'],
    ['换成月夜后钓上一条鱼', 1, () => +caughtAt(2), 'fish'],
    ['集齐玻璃温室的三张邮票', 3, () => stamps(3), 'garden'],
    ['晴天、晚霞和月夜各钓到鱼', 3, () => [0, 1, 2].filter(caughtAt).length, 'fish'],
    [
      '转动镜头，拍一张侧面照',
      1,
      () => +(book().sideShot || Object.values(book().photos).some((p) => !!p.v.angle)),
      'side',
    ],
    ['在岛主手册选一次朋友头像，结伴归航', 1, () => +(s.portrait != null), 'friends'],
    ['在图鉴中收集不同的鱼', 6, () => Object.keys(s.fish).length, 'fish'],
    ['接通雨水花园的「一泉两田」并拍照', 1, () => +!!book().photos[26], 26],
    ['收录晴天、晚霞、月夜三种照片', 3, () => [0, 1, 2].filter(shotAt).length, 'light'],
    ['为庆典备餐，任意一天交出至少三单', 3, () => Math.max(s.bestDay || 0, s.done), 'orders'],
  ]
  function gateReady(n) {
    return (
      n > 0 && n < gates.length && n === book().level && !access(n) && s.cape && gates[n][2]() >= gates[n][1]
    )
  }
  function need(n) {
    const [title, target, score] = gates[n]
    if (n === 0) {
      if (returned()) return '试航船已靠岸，回主岛接船即可解锁。'
      if (s.trip) return '试航还需 ' + clocked(s.trip.end) + '，到港后接船解锁。'
      if (score() >= target) return '交单已完成，到主岛码头试航 3 分钟，接船解锁。'
      return title + ' ' + score() + '/' + target + '，完成 3 分钟试航并接船。'
    }
    const missing = n === 9 || n === 14 ? tides.filter((_, i) => !(n === 9 ? caughtAt(i) : shotAt(i))) : []
    return (
      title +
      '　' +
      Math.min(score(), target) +
      ' / ' +
      target +
      (missing.length ? '（还差' + missing.join('、') + '）' : '')
    )
  }
  function gateGo(n) {
    if (n !== region || n !== book().level || access(n)) return
    const goto = gates[n][3]
    if (Number.isInteger(goto)) return openNote(goto)
    if (goto === 'garden') return port(3)
    if (goto === 'side') return openNote(0)
    if (goto === 'light') return openNote(2)
    homePort()
    if (goto === 'trial') return s.total < 2 ? orders() : harbor()
    if (goto === 'orders') orders()
    if (goto === 'mill') mill()
    if (goto === 'harbor') harbor()
    if (goto === 'bag') bag()
    if (goto === 'friends') residents()
    if (goto === 'fish') {
      if (n === 7) light = 2
      if (n === 9) light = [0, 1, 2].find((i) => !caughtAt(i)) ?? phase()
      fishAction('fish')
    }
    if (goto === 'hunt') tide('hunt')
  }
  function lockedPort(n) {
    const prior = n > book().level
    const [name, story] = lands[n]
    const jump = Number.isInteger(gates[n][3])
      ? '去拍照'
      : {
          trial: s.total < 2 ? '去交单' : returned() ? '去接船' : s.trip ? '看航程' : '去试航',
          harbor: '去码头',
          mill: '去磨坊',
          orders: '去交单',
          bag: '去仓库',
          hunt: '去寻宝',
          garden: '看温室来信',
          friends: '去选头像',
          fish: n === 7 ? '去月夜钓鱼' : '去钓鱼',
          light: '去拍照',
          side: '去拍照',
        }[gates[n][3]]
    openBox(
      pad(n + 1) + '　' + name + ' · 未解锁',
      '<div class="postcard">' +
        icon('seal' + n) +
        '<div><b>' +
        name +
        '</b><p>' +
        story +
        '</p></div></div>' +
        (prior ? note('先建成第 ' + n + ' 岛「' + lands[n - 1][0] + '」的地标，再来开启这里。') : '') +
        '<div class="manifest"><b>开岛任务</b><span>' +
        need(n) +
        '</span></div>' +
        '<div class="rowB">' +
        btn('map', '海图', 'line') +
        (prior
          ? btn('port:' + book().level, '看当前岛')
          : gateReady(n)
            ? btn('unlock:' + n, n === 5 ? '交 2 木解锁' : n === 6 ? '交 3 麦解锁' : '解锁此岛')
            : btn('gateGo:' + n, jump)) +
        '</div>',
    )
  }
  function material(n) {
    const paid = n === 0 && book().paid
    return { logs: lands[n][3] - (paid ? 2 : 0), flowers: lands[n][4] - (paid ? 1 : 0) }
  }
  function canBuild(n) {
    const { logs, flowers } = material(n)
    return access(n) && n === book().level && s.wood >= logs && s.seeds >= flowers && stamps(n) >= 2
  }
  function exchange(n) {
    if (!access(n) || n !== book().level || book().swaps.includes(n)) return 0
    const { logs, flowers } = material(n)
    return s.wood < logs && s.seeds > flowers ? 1 : s.seeds < flowers && s.wood > logs ? -1 : 0
  }
  function routeHint() {
    const n = book().level
    if (!s.cape || n >= lands.length) return ''
    if (!access(n)) return note('下一座 · ' + lands[n][0] + '：' + need(n))
    const { logs, flowers } = material(n)
    const w = Math.max(0, logs - s.wood),
      f = Math.max(0, flowers - s.seeds)
    return note(
      lands[n][2] +
        ' · ' +
        (w || f ? '还差 ' + [w && w + ' 木料', f && f + ' 花种'].filter(Boolean).join('、') : '建材已齐') +
        '。' +
        (exchange(n)
          ? '本章可在海图换一次材料。'
          : w
            ? '建议去松木湾。'
            : f
              ? '建议去花种岛。'
              : '回海图查看来信。'),
      true,
    )
  }
  const tides = ['晴天', '晚霞', '月夜']
  function viewIsland() {
    if (!journey) return
    if (journey.map) return { map: true, tone: 0, done: book().level, opened: lastOpen() }
    const { n, v, task, shot } = journey
    const ok = solved(),
      visitors = ok && task.reward ? task.reward(v.m) : {}
    for (const [key, cell] of Object.entries(visitors))
      if (cell == null) visitors[key] = vacant({ ...v.m, ...visitors }, () => true)
    return {
      map: false,
      index: n,
      layout: { ...v.m, ...visitors },
      wet: task.fixed ? [...wet(v.m, v)] : [],
      turns: v.turns,
      angle: v.angle,
      tone: v.tone,
      shot: !!shot,
    }
  }
  function showMap() {
    box.close()
    journey = { map: true }
    $('notice').textContent = ''
    $('play').hidden = true
    $('explore').hidden = false
    drawMap()
  }
  function drawMap() {
    const n = book().level,
      letters = Object.keys(book().photos).length
    $('explore').innerHTML =
      '<div class="seaHead chartHead">' +
      '<div><b>风屿群岛</b><small>开放 ' +
      (lastOpen() + 1) +
      '/' +
      lands.length +
      '<span>建成 ' +
      n +
      '</span></small></div>' +
      btn('memories', '相册 · ' + letters, 'spray') +
      '</div>' +
      btn('homePort', '<img alt="" src="' + homeIsland + '"><span>我的主岛</span>', 'homeIsland') +
      '<div id="berths">' +
      lands
        .map(([name], i) =>
          btn(
            'port:' + i,
            '<em>' + pad(i + 1) + '</em>' + name + (i < n ? ' ✓' : ''),
            'port ' + (access(i) ? (i === n ? 'current' : '') : 'locked'),
          ),
        )
        .join('') +
      '</div>' +
      '<div class="mapTip">' +
      (n === lands.length
        ? btn('weekly', '本周来信 · 第 ' + seasonCount() + ' 周', 'btn')
        : btn(
            'port:' + n,
            (access(n) ? (stamps(n) < 2 ? '去回信' : '查看地标') : gateReady(n) ? '解锁新岛' : '看开岛任务') +
              ' · ' +
              lands[n][0],
            'btn',
          )) +
      '<small>' +
      (n === lands.length
        ? '所有地标已建成，旧信还能补拍'
        : !s.cape
          ? need(0)
          : '点击岛屿查看条件，按编号依次开放') +
      '</small></div>'
  }
  function homePort() {
    box.close()
    journey = null
    $('explore').hidden = true
    $('explore').replaceChildren()
    $('play').hidden = false
    w?.aim()
  }
  function port(n) {
    if (!lands[n]) return
    region = n
    if (!access(n)) return lockedPort(n)
    const [name, story, build] = lands[n],
      done = n < book().level
    const { logs, flowers } = material(n),
      swap = exchange(n)
    const supplied = s.wood >= logs && s.seeds >= flowers
    const status = done
      ? note('已建成 · ' + build + '。留下的信还可以继续完成。', true)
      : '<div class="manifest"><b>' +
        build +
        ' · 已回信 ' +
        stamps(n) +
        ' / 3 封</b><span>木料 ' +
        s.wood +
        ' / ' +
        logs +
        '</span><span>花种 ' +
        s.seeds +
        ' / ' +
        flowers +
        '</span></div>'
    openBox(
      pad(n + 1) + '　' + name,
      '<div class="postcard">' +
        icon('seal' + n) +
        '<div><b>' +
        build +
        '</b><p>' +
        story +
        '</p></div></div>' +
        status +
        (done
          ? ''
          : note(
              (stamps(n) < 2 ? '任选 2 封来信，布置后拍照。' : '回信已达标。') +
                (supplied ? '建材已齐。' : '到主牧场码头远航收集建材。'),
              canBuild(n),
            )) +
        [0, 1, 2]
          .map((j) => {
            const id = n * 3 + j,
              done = book().photos[id]
            const [who] = mailFor(id)
            return prod(
              locals[who][0],
              notes[id].title,
              locals[who][1] +
                ' · ' +
                (done ? '第 ' + done.day + ' 天回信' : book().drafts[id] ? '上次的摆法已保存' : '等你回信'),
              btn('letter:' + id, done ? '再摆一次' : '去布置', done ? 'line' : 'btn'),
            )
          })
          .join('') +
        (swap
          ? btn('barter', swap > 0 ? '用 1 花种换 1 木料' : '用 1 木料换 1 花种', 'line') +
            note('每章仅可调换一次，多余的材料才可交换。')
          : '') +
        '<div class="rowB">' +
        btn('map', '海图', 'line') +
        (done
          ? btn('memories', '看相册')
          : !supplied
            ? btn('toDock', returned() ? '去接船' : '去码头')
            : btn('found:' + n, '建成地标', 'btn', !canBuild(n))) +
        '</div>',
    )
  }
  function buildLand(n) {
    showMap()
    openBox(
      n === lands.length - 1 ? '归航 · 一座长大的岛' : '建成了 · ' + lands[n][2],
      prod(
        'seal' + n,
        lands[n][0],
        n === lands.length - 1
          ? '十六座地标都点亮了。每周会有一位老朋友寄来新信。'
          : '下一站 · ' + lands[n + 1][0],
      ) +
        note(
          '第 ' + (day() + 1) + ' 天，完成了 ' + s.voyages + ' 趟远航。还有没拍下的风景，随时可以回去。',
          true,
        ) +
        '<div class="rowB">' +
        btn('memories', '翻看相册', 'line') +
        (n < lands.length - 1 ? btn('port:' + (n + 1), '去下一站') : btn('weekly', '本周来信')) +
        '</div>',
    )
  }
  function challenge(id) {
    if (id < notes.length) return notes[id]
    const week = id - notes.length,
      original = notes[baseLetter(id)]
    const tone = original.tone ?? (week + 1) % 3,
      camera = original.camera ?? (week % 2 ? 1 : -1)
    return {
      ...original,
      tone,
      camera,
      title: '第 ' + (week + 1) + ' 周 · ' + original.title,
      checks: (m, v) => [
        ...original.checks(m, v),
        [
          v.tone === tone && v.angle === camera,
          tides[tone] + '合影，镜头' + ['向左', '回正', '向右'][camera + 1],
        ],
      ],
    }
  }
  const homeIndex = (id) => Math.floor(baseLetter(id) / 3)
  const fork = (x) => JSON.parse(JSON.stringify(x))
  function setup(task) {
    const m = { ...task.goal },
      turns = {}
    if (!task.fixed) {
      for (let offset = 1; offset <= 12; offset++) {
        for (const k in m) m[k] = (task.goal[k] * 5 + offset) % 12
        if (!task.checks(m, { angle: 0, tone: 0, recipe: 0, turns }).every(([on]) => on)) break
      }
    }
    for (const k in task.turns) turns[k] = (task.turns[k] + 1) % 4
    return { m, turns, tone: 0, angle: task.camera === 0 ? 1 : 0, recipe: 0 }
  }
  function solved() {
    const { task, v } = journey
    return task.checks(v.m, v).every(([ok]) => ok)
  }
  function openNote(id, shot = false) {
    if (!Number.isInteger(id) || id < 0 || id >= notes.length + seasonCount()) return
    const n = homeIndex(id),
      task = challenge(id),
      j = book()
    if (shot ? !j.photos[id] : !access(n)) return
    region = n
    const source = shot ? j.photos[id].v : j.drafts[id] || j.photos[id]?.v
    const v = source ? fork(source) : setup(task)
    box.close()
    journey = { n, task, id, v, shot, selected: null, undo: [] }
    renderNote()
  }
  function renderNote() {
    const { v, n, task, shot, id, selected, undo } = journey
    $('play').hidden = true
    $('explore').hidden = false
    const place = lands[n][0],
      tag = id >= notes.length ? '每周来信' : '第 ' + (n + 1) + ' 章'
    const flow = task.fixed,
      ok = solved()
    const head =
      '<div class="seaHead">' +
      btn(shot ? 'memories' : 'backPort', shot ? '‹ 相册' : '‹ 选信', 'spray') +
      '<div><b>' +
      place +
      '</b><small>' +
      tag +
      '</small></div>' +
      btn('map', '海图', 'spray') +
      '</div>'
    if (shot) {
      $('explore').innerHTML =
        head +
        '<div class="postTitle"><b>' +
        task.title +
        '</b>　第 ' +
        book().photos[id].day +
        ' 天　' +
        btn('postSave', '保存照片', 'btn') +
        '</div>'
      return
    }
    const goals = task
      .checks(v.m, v)
      .map(([on, t]) => '<li class="' + (on ? 'ok' : '') + '">' + t + '</li>')
      .join('')
    const extra =
      book().level === 10 && !access(10) && !gateReady(10) && id === 0 && !v.angle
        ? '开岛任务：点「左」或「右」再拍照'
        : book().level === 14 && !access(14) && !gateReady(14) && id === 2 && shotAt(v.tone)
          ? '开岛任务：切换至' + tides.filter((_, i) => !shotAt(i)).join('或') + '再拍照'
          : ''
    const advice = ok
      ? extra || '就这样，拍张照吧！'
      : flow
        ? '点水渠，顺时针转动一格'
        : selected
          ? '选中' + tiles[selected] + '，点格子移动或交换'
          : '点物件，再点格子。相邻只算上下左右'
    const picks = task.recipe
      ? '<div class="recipes">' +
        ['面包', '野餐篮', '对半分']
          .map((t, j) => btn('menuPick:' + (j + 1), t, v.recipe === j + 1 ? 'line chosen' : 'line'))
          .join('') +
        '</div>'
      : ''
    const [who, wish] = mailFor(id)
    const info =
      '<aside id="instructions"><h2>' +
      task.title +
      '</h2>' +
      crewCard(who, wish) +
      '<ul>' +
      goals +
      '</ul>' +
      picks +
      '<div class="puzzleOps">' +
      btn('undoMove', '撤回', 'line', !undo.length) +
      btn('resetNote', '重摆', 'line') +
      btn('nudge', '帮摆一步', 'line', ok) +
      '</div></aside>'
    const dial =
      '<div class="photoOps">' +
      btn('cameraStep:-1', '↶ 左', 'glass', v.angle <= -1) +
      btn('cameraStep:0', '正面', 'glass', v.angle === 0) +
      btn('cameraStep:1', '右 ↷', 'glass', v.angle >= 1) +
      btn('sky', tides[v.tone] + ' ↻', 'glass') +
      '</div>'
    const tip =
      '<div id="noteFoot"><div role="status">' +
      advice +
      '</div>' +
      dial +
      btn('takeShot', book().photos[id] ? '重拍 · 保留原照' : '拍照回信', 'btn', !ok) +
      '</div>'
    const layout = viewIsland().layout
    const tags = squares
      .map((i) => {
        const key = Object.keys(layout).find((k) => layout[k] === i),
          name = tiles[key] || ''
        const label = task.fixed && pipes.includes(key) ? '' : name || '+'
        const captive = key && !(key in v.m)
        const cls =
          'ground ' +
          (selected && key === selected ? 'picked ' : '') +
          (name ? 'asset ' : '') +
          (captive ? 'visitor' : '')
        return (
          '<button data-do="cell:' +
          i +
          '" class="' +
          cls +
          (label ? '' : ' channel') +
          '" aria-label="' +
          (row(i) + 1) +
          ' 行 ' +
          (col(i) + 1) +
          ' 列：' +
          (name || '空地') +
          '"><span>' +
          label +
          '</span></button>'
        )
      })
      .join('')
    $('explore').innerHTML = head + info + '<div id="boardPins">' + tags + '</div>' + tip
  }
  function moveItem(v, key, i) {
    const other = Object.keys(v.m).find((k) => v.m[k] === i)
    if (other) v.m[other] = v.m[key]
    v.m[key] = i
  }
  function nudge() {
    const { v, task } = journey
    for (const [k, i] of Object.entries(task.goal))
      if (v.m[k] !== i) {
        moveItem(v, k, i)
        return
      }
    for (const k in task.turns)
      if (task.turns[k] !== v.turns[k]) {
        v.turns[k] = task.turns[k]
        return
      }
    for (const [key, val] of [
      ['recipe', task.recipe],
      ['angle', task.camera],
      ['tone', task.tone],
    ]) {
      if (val !== undefined && v[key] !== val) {
        v[key] = val
        return
      }
    }
  }
  function editNote(a, i) {
    const j = journey,
      { task, v } = j
    const before = fork(v)
    if (a === 'cell') {
      const key = Object.keys(v.m).find((k) => v.m[k] === i)
      if (task.fixed) {
        if (key in v.turns) v.turns[key] = (v.turns[key] + 1) % 4
      } else if (j.selected) {
        moveItem(v, j.selected, i)
        j.selected = null
      } else if (key) j.selected = key
    } else if (a === 'undoMove') {
      if (j.undo.length) j.v = j.undo.pop()
    } else if (a === 'nudge') nudge()
    else if (a === 'resetNote') j.v = setup(task)
    else if (a === 'menuPick') v.recipe = i
    else if (a === 'sky') v.tone = (v.tone + 1) % 3
    else if (a === 'cameraStep') v.angle = i
    if (a !== 'cell') j.selected = null
    if (a !== 'undoMove' && JSON.stringify(before) !== JSON.stringify(j.v)) {
      j.undo.push(before)
      if (j.undo.length > 24) j.undo.shift()
    }
    book().drafts[j.id] = j.v
    renderNote()
  }
  function photograph(old) {
    const { id, n, task } = journey
    delete drafts[id]
    const j = book()
    const gate = gateReady(j.level) && n < j.level
    const next = [0, 1, 2].map((i) => n * 3 + i).find((i) => !j.photos[i] && i !== id)
    const [who, , thanks] = mailFor(id)
    const stamp =
      '<div class="stampScene"><div>' +
      icon('seal' + n) +
      '<strong>' +
      task.title +
      '</strong><small>' +
      lands[n][0] +
      '　·　第 ' +
      (day() + 1) +
      ' 天</small></div></div>'
    openBox(
      old ? '重拍完成' : '收到一张新邮票',
      stamp +
        crewCard(who, thanks) +
        '<p class="reminder">' +
        (old
          ? '原照已保留，本次可单独下载'
          : id >= notes.length
            ? '本周回信已寄出'
            : '已收集 ' +
              stamps(n) +
              ' / 3　·　' +
              (stamps(n) >= 2 ? '来信目标已达成' : '再拍一张完成来信目标')) +
        '</p>' +
        (gate ? note('任务完成，可以解锁「' + lands[j.level][0] + '」了。', true) : '') +
        '<div class="rowB">' +
        btn('postSave', '保存照片', 'line') +
        btn('backPort', '选信', 'line') +
        (gate
          ? btn('port:' + j.level, '去开岛')
          : id >= notes.length
            ? btn('map', '回海图')
            : canBuild(n)
              ? btn('found:' + n, '建成地标')
              : next != null
                ? btn('letter:' + next, '下一封')
                : btn('map', '海图')) +
        '</div>',
    )
  }
  function album() {
    const ids = Object.keys(book().photos)
      .map(Number)
      .sort((a, b) => book().photos[b].day - book().photos[a].day)
    openBox(
      '海岛相册 · ' + ids.length,
      (!ids.length
        ? s.cape
          ? note('布置好花园并拍照，作品就会留在这里。') + btn('garden', '去回信')
          : note('完成主岛试航并接船后，解锁第 1 岛「灯塔花园」。') + btn('garden', '看开岛任务')
        : '') +
        '<div class="collection">' +
        ids
          .map((i) =>
            btn(
              'review:' + i,
              icon('seal' + homeIndex(i)) +
                '<b>' +
                challenge(i).title +
                '</b><small>第 ' +
                book().photos[i].day +
                ' 天</small>',
              'print',
            ),
          )
          .join('') +
        '</div>' +
        (seasonCount() ? btn('weekly', '灯塔邮局', 'line') : '') +
        btn('map', '回海图', 'line'),
    )
  }
  function weekly() {
    const count = seasonCount()
    if (count)
      openBox(
        '灯塔邮局',
        note('每个周一收到一封新信。旧信保留，可以随时补拍。') +
          Array.from({ length: count }, (_, i) => notes.length - 1 + count - i)
            .map((id) =>
              prod(
                'seal' + homeIndex(id),
                challenge(id).title,
                book().photos[id] ? '已回信' : '待布置',
                btn('letter:' + id, '去看看', 'line'),
              ),
            )
            .join(''),
      )
  }
  function islandClick(a, i) {
    if (a === 'map') showMap()
    else if (a === 'garden') {
      showMap()
      port(0)
    } else if (a === 'homePort') homePort()
    else if (a === 'toDock') {
      homePort()
      harbor()
    } else if (a === 'backPort') {
      const n = journey.n
      showMap()
      port(n)
    } else if (a === 'letter' || a === 'review') openNote(i, a === 'review')
    else if (a === 'gateGo') gateGo(i)
    else if (a === 'postSave') {
      if (journey.shot || !w) save()
      else {
        journey.shot = true
        w.state(scene())
        save()
        journey.shot = false
      }
    } else if (
      journey &&
      !journey.map &&
      ['cell', 'cameraStep', 'sky', 'menuPick', 'nudge', 'resetNote', 'undoMove'].includes(a)
    )
      editNote(a, i)
  }
  function locateGarden(pts) {
    const host = $(journey.map ? 'berths' : 'boardPins')
    if (!host) return
    const width = pts[0] && pts[1] ? Math.abs(pts[0][0] - pts[1][0]) * innerWidth * 0.009 : 65
    const hit = journey.map ? Math.min(155, Math.abs(pts[4][1] - pts[0][1]) * innerHeight * 0.0062) : 0
    for (const [i, el] of Array.from(host.children).entries()) {
      const p = pts[i]
      if (!p) continue
      el.style.left = p[0] + '%'
      el.style.top = p[1] + '%'
      if (!journey.map) {
        el.style.width = Math.min(151, width) + 'px'
        el.style.height = Math.max(22, Math.min(114, width * 0.74)) + 'px'
      } else el.style.setProperty('--portHeight', hit + 'px')
    }
  }
  // 在无法创建 WebGL 的设备上保留整套布置和相册功能。
  // Decode the small sprite set only for the static renderer.
  let gardenImages
  async function loadGardenImages() {
    const { default: pieces } = await import('./garden-icons.json')
    const all = { ...pieces }
    lands.forEach((_, i) => (all['seal' + i] = icons['seal' + i]))
    await Promise.all(
      Object.keys(all).map(async (key) => {
        const image = new Image()
        image.src = all[key]
        await image.decode()
        all[key] = image
      }),
    )
    return all
  }
  async function flatGarden() {
    const id = token
    if (!gardenImages) {
      flat.hidden = true
      gardenImages = loadGardenImages()
    }
    const sprites = await gardenImages.catch(() => ({}))
    if (signal.aborted || token !== id || !journey) return
    flat.hidden = false
    const state = viewIsland(),
      map = state.map
    const W = innerWidth,
      H = innerHeight
    const density = Math.min(2, 1440 / Math.max(W, H))
    flat.width = Math.round(W * density)
    flat.height = Math.round(H * density)
    flat.style.width = flat.style.height = '100%'
    flat.style.maskImage = 'none'
    const ctx = flat.getContext('2d')
    ctx.scale(flat.width / W, flat.height / H)
    const sea = ctx.createRadialGradient(W / 2, H / 2, 0, W / 2, H / 2, Math.max(W, H) * 0.72)
    sea.addColorStop(0, ['#5fddd1', '#ffbb7c', '#35779b'][state.tone])
    sea.addColorStop(1, ['#086b9b', '#984f60', '#123660'][state.tone])
    ctx.fillStyle = sea
    ctx.fillRect(0, 0, W, H)
    const side = W >= 850 || (H < 560 && W > H * 1.42)
    const rail = map || state.shot || !side ? 0 : W >= 850 ? 305 : 240
    const rows = map ? 4 : 3
    const top = map ? mapTop(H) : state.shot ? 0 : side ? 54 : $('instructions').getBoundingClientRect().bottom + 10
    const floor = H - (map ? (H < 540 ? 52 : 94) : state.shot ? 0 : side ? 90 : 126)
    const dy = Math.min((floor - top) / rows, (W - rail) / (map ? 2.7 : 4))
    const dx = Math.min((W - rail - 12) / 4, dy * (map ? 1.7 : 1.25))
    const pts = {}
    const middle = (top + floor) / 2
    const radius = Math.min(dx, dy) * 0.44
    const cells = Array.from({ length: rows * 4 }, (_, i) => {
      const r = row(i),
        c = map && r % 2 ? 3 - col(i) : col(i)
      const x = (W + rail) / 2 + (c - 1.5) * dx + (map ? 0 : state.angle * (r - 1) * dx * 0.13)
      const y = middle + (r - (rows - 1) / 2) * dy
      pts[i] = [(x * 100) / W, ((y + radius * 0.55) * 100) / H]
      return [x, y]
    })
    if (map) {
      ctx.beginPath()
      for (const [x, y] of cells) ctx.lineTo(x, y)
      ctx.setLineDash([3, 5])
      ctx.lineWidth = 2
      ctx.strokeStyle = '#fff8cfcc'
      ctx.stroke()
    }
    cells.forEach(([x, y], i) => {
      const key = map ? 'seal' + i : Object.keys(state.layout).find((k) => state.layout[k] === i)
      ctx.save()
      ctx.translate(x, y)
      if (!map) {
        ctx.fillStyle = (i + row(i)) % 2 ? '#cbe77e' : '#b9dc72'
        ctx.beginPath()
        ctx.roundRect(-dx * 0.48, -dy * 0.48, dx * 0.96, dy * 0.96, radius * 0.35)
        ctx.fill()
      }
      if (key) {
        if (!map && pipes.includes(key)) {
          const wet = state.wet.includes(key)
          ctx.beginPath()
          for (const from of openings[key]) {
            const d = (from + state.turns[key]) % 4
            ctx.moveTo(0, 0)
            ctx.lineTo(([0, 1, 0, -1][d] * dx) / 2, ([-1, 0, 1, 0][d] * dy) / 2)
          }
          ctx.lineCap = 'round'
          ctx.lineWidth = radius * 0.94
          ctx.strokeStyle = '#dc9d56'
          ctx.stroke()
          ctx.lineWidth = radius * 0.56
          ctx.strokeStyle = wet ? '#23b8d4' : '#916646'
          ctx.stroke()
          ctx.restore()
          return
        }
        const img = sprites[key]
        if (!img) {
          ctx.fillStyle = '#143a39'
          ctx.font = 'bold 13px sans-serif'
          ctx.textAlign = 'center'
          ctx.fillText(map ? pad(i + 1) : tiles[key], 0, -8)
          ctx.restore()
          return
        }
        const size = radius * (map ? 2.22 : 1.54)
        const scale = size / Math.max(img.width, img.height)
        if (map && !access(i)) ctx.globalAlpha = 0.74
        ctx.translate(0, -radius * 0.21)
        ctx.scale(scale, scale)
        ctx.drawImage(img, -img.width / 2, -img.height / 2)
      }
      ctx.restore()
    })
    locateGarden(pts)
  }
  // 居民的名字、入岛条件和来信。熟悉度只取自已有的牧场记录。
  const locals = [
    ['captain', '阿帆', '领航员', '到达风屿', () => true],
    ['hen', '团团', '鸡舍管家', '交出第一篮早餐', () => s.total > 0],
    ['palbunny', '麦芽', '面包师', '招待一次访客', () => s.bakes > 0],
    ['palegret', '小白', '灯塔守望者', '接回试航的小船', () => s.cape],
    ['palcrab', '钳钳', '赶海员', '首次找齐海星', () => !!s.tideEnd],
    ['palowl', '灯芯', '夜班邮差', '钓上一条月夜的鱼', () => fishNames.slice(6).some((k) => s.fish[k])],
    ['cow', '奶糖', '牧场新邻居', '建好奶牛场', () => s.cow],
    ['palhog', '栗子', '园丁', '收到第一张邮票', () => Object.keys(book().photos).length > 0],
    ['palfox', '松果', '木匠', '完成 4 趟远航', () => s.voyages >= 4],
    ['palbee', '蜜糖', '花匠', '建成玻璃温室', () => book().level >= 4],
    ['bot', '咔咔', '小管家', '雇一次收获管家', () => s.until > 0],
  ]
  const mailbag = [
    [3, '我飞了整夜，想在一朵白花旁，找个能听见浪声的地方。', '灯亮了，今晚终于不用在船桅上睡觉。'],
    [2, '白羽毛的朋友午睡时，我也能来松树下坐坐吗？', '树影刚好盖住我的耳朵。下回我带面包！'],
    [7, '我想从屋子一路闻着花香走到海边。', '一路上，我数出了两种颜色的脚印。'],
    [6, '桥那边有水喝吗？我怕一脚踩坏刚开的花。', '新水槽里的水，还有一点青草味。'],
    [2, '我的胡萝卜才刚冒芽，可得给奶糖留条绕路。', '菜地有门了，今晚可以安心睡了。'],
    [8, '木桥架好了！帮我从桥头拍张两座屋顶的合影吧。', '左右各一盏灯，远远就知道到家了。'],
    [2, '柴火已经点好。第一炉面包，就用今天新磨的麦子吧。', '闻到了吗？风里全是烤麦子的香气。'],
    [8, '午休只有一小会儿，想找一处听不见磨坊的树荫。', '面包屑全分给小鸟了。'],
    [2, '只剩一份麦子了。来吃早餐的朋友却有两位。', '一人一半，刚出炉的面包最适合分享。'],
    [9, '我在梦里见过粉色的花。红花和白花能变出来吗？', '看！花瓣像傍晚的天空。'],
    [9, '温室里的小黄花，总是躲在松树的影子里。', '它抬头了，像一轮小太阳。'],
    [7, '我想用三朵不同颜色的花，在玻璃上画一道晚霞。', '从海上望过来，一定也很好看。'],
    [4, '海水退去前，能帮我给小水池留一条回家的路吗？', '涨潮啦！我都不用倒着走了。'],
    [4, '听说白石头晒热了，很适合睡午觉。', '肚皮暖烘烘的，连钳子也想打个盹。'],
    [4, '芦苇带来远方的种子，等下一场潮水送它上岸。', '明年这儿也会有芦苇荡吧。'],
    [8, '我能从一棵树跳到另一棵树。还差最后一跳就到家啦！', '明天我带你走一趟树梢小路。'],
    [8, '早晨推开窗，我想一眼就能看见海。', '第一班船回港了，我看得清清楚楚。'],
    [8, '给海边的朋友送一袋松果。灌木能帮我接住掉下来的那颗吗？', '一颗也没少，这袋是给你的。'],
    [9, '花粉得趁新鲜带回家。能把花园种在我家门口吗？', '这一罐是红花蜜，下一罐是白花蜜。'],
    [6, '小路上总有蜜蜂迎面飞来，我的鼻子好痒。', '谢谢你！今天顺顺当当送到了码头。'],
    [9, '从黄花到白花，我想在半路歇一口气。', '今天的蜜里有三种香味，你尝出来了吗？'],
    [5, '海上有条小船找不到家。替我照亮它，别照醒我呀。', '船靠岸了。唔，我也该睡了。'],
    [0, '夜雾里我只认得桥头的两盏灯，一盏金黄，一盏海蓝。', '从两道光中间穿过去，就闻到家的味道了。'],
    [5, '我答应替大家守夜，树上得有个不刺眼的角落。', '风把信送来了，天一亮就投进你的邮箱。'],
    [7, '第一场雨落下来了，麦田还在等水喝。', '新芽冒出来了，比我的刺还尖！'],
    [8, '泉水遇到山脚就停了。这里还缺一个转弯。', '听到了吗？水在石头下唱歌。'],
    [6, '我的菜和团团的麦子都渴了，能分一半泉水给它们吗？', '两片田一起喝饱了！'],
    [3, '我早班，灯芯晚班。干脆在同一片芦苇荡安个家吧。', '听见第一声蛙鸣了，该换班了。'],
    [0, '小白喜欢浅水，我喜欢礁石。我们还想时常见面。', '隔着一池水，正好能打招呼。'],
    [5, '在太阳落进海里之前，我们还来得及拍张合照吗？', '看，照片里还留着最后一缕橘色的光。'],
    [0, '我把三条船都擦亮了。向右一点，能看清帆的颜色吗？', '咔嚓！连海风都被装进相片里了。'],
    [8, '帆鼓起来时会碰到松枝。换个位置，让风先走。', '一阵风，三条船，同时出港。'],
    [0, '送你一张金色的明信片。要从桥左边看才有那个颜色。', '这场晚霞，我一直想带回来给你。'],
    [3, '你还记得第一天那朵白花吗？我想带麦芽回去看看。', '花还在原来的地方。我们都长大了。'],
    [2, '松果带了树籽，小白带了贝壳。我把那张野餐布也带来了。', '这么久没见，坐下就有说不完的话。'],
    [0, '还记得第一趟试航吗？今晚把灯点亮，叫大家回来吧。', '等到你的船啦！灯塔那边，还有四座岛在等我们。'],
    [4, '我捡到一粒粉色的种子，想在礁石旁种一个家。', '潮水带来了第一群小鱼。'],
    [3, '风大时，礁石后面总有一处平静的水面。', '这里刚好够小蟹把钳子伸出来。'],
    [0, '下次退潮，陪我一起等到天边变成粉色吧。', '海面像一朵盛开的花。'],
    [7, '高处的田还没喝到水，我们从山脚绕个弯吧。', '山顶的麦子也在点头呢。'],
    [8, '山林里的水路缺了几段，你听见水声了吗？', '我可以顺着流水回家啦！'],
    [6, '让清泉分成两股，哪边的庄稼也别落下。', '今天的两块田一样绿。'],
    [2, '灯芯说要给我留一束光，我有点紧张。', '最后排也能看清我的耳朵！'],
    [5, '我在树上起个头，松果会从木桥那边接上。', '原来岛上的风也会唱歌。'],
    [7, '风车停下来之前，给我拍一张谢幕照吧。', '这是全岛最响亮的一次掌声。'],
    [0, '让两面帆守在桥边，迎接回港的客人。', '看，朋友们全都来了。'],
    [6, '面包刚出炉，帮我给每个朋友留个位置。', '我闻到第一炉面包的香味了。'],
    [0, '从第一趟试航，到今天的十六座岛。再陪我看一次日落吧。', '每一盏灯都认得回家的路。明天，信箱见！'],
  ]
  const mailFor = (id) => mailbag[baseLetter(id)]
  const unlocked = () => locals.filter((x) => x[4]()).length
  const face = () => (locals[s.portrait]?.[4]() ? s.portrait : 0)
  const crewCard = (id, line) =>
    '<div class="crewCall">' +
    icon(locals[id][0]) +
    '<div><b>' +
    locals[id][1] +
    '　·　' +
    locals[id][2] +
    '</b><p>' +
    line +
    '</p></div></div>'
  function residents() {
    openBox(
      '岛主手册',
      crewCard(face(), '结识了 ' + unlocked() + ' / ' + locals.length + ' 位朋友。点亮的头像可以换上。') +
        '<div class="friends">' +
        locals
          .map(([img, name, role, task, check], i) =>
            btn(
              'pickFace:' + i,
              icon(img) +
                '<b>' +
                name +
                '</b><small>' +
                (face() === i ? '当前头像' : check() ? role : task) +
                '</small>',
              face() === i ? 'selected' : '',
              !check(),
            ),
          )
          .join('') +
        '</div>' +
        '<div class="rowB">' +
        btn('help', '玩法指南', 'line') +
        btn('map', '群岛来信') +
        '</div>',
    )
  }
  function profile() {
    const avatar = $('profile'),
      n = unlocked()
    const token = face() + ':' + n
    if (avatar.dataset.status !== token) {
      avatar.dataset.status = token
      avatar.innerHTML =
        '<span>' +
        icon(locals[face()][0]) +
        '</span><div>风屿牧场<small>岛友 ' +
        n +
        ' / ' +
        locals.length +
        '<i><u style="width:' +
        (n / locals.length) * 100 +
        '%"></u></i></small></div>'
    }
  }
  function errand() {
    const [action, h] = progress()
    const errands = {
      wheat: ['wheat', '收割金黄的麦子'],
      egg: ['egg', '捡起鸡舍的蛋'],
      orders: ['orders', h],
      gather: ['bag', h],
      mill: ['palbunny', h],
      harbor: ['skiff', h],
      fish: ['fish2', h],
      map: ['parcel', h],
    }
    const [img, title] = errands[action] || ['captain', h]
    const el = $('mission')
    el.dataset.do = 'daily'
    el.innerHTML =
      icon(img) +
      '<div><small>' +
      ('今日手账　' + '已交 ' + s.done + ' 单') +
      '</small><strong>' +
      (action === 'orders' && s.items.milk ? '选择要送去的货物' : title) +
      '</strong></div><b>›</b>'
  }
  function track() {
    const count = Object.keys(s.fish).length
    $('outing').innerHTML = icon('fish2') + '<span>海钓</span><small>' + count + '/9</small>'
    $('atlasBtn').innerHTML =
      icon('parcel') +
      '<span>群岛来信</span>' +
      (book().level < lands.length &&
      (access(book().level) ? stamps(book().level) < 2 || canBuild(book().level) : gateReady(book().level))
        ? '<b class="flag"></b>'
        : '')
    $('tideBtn').innerHTML = icon('star') + '<span>寻宝</span>'
  }
  let audioBus
  function playCue(kind) {
    if (quiet || document.hidden || !window.AudioContext) return
    try {
      audioBus ??= new AudioContext()
      if (audioBus.state === 'suspended') audioBus.resume().catch(() => {})
      const notes =
        kind === 'win'
          ? [523, 659, 784, 1047]
          : kind === 'get'
            ? [659, 880]
            : kind === 'bite'
              ? [880, 1047, 880]
              : kind === 'sail'
                ? [392, 523, 659]
                : [480]
      notes.forEach((hz, i) => {
        const o = audioBus.createOscillator(),
          v = audioBus.createGain(),
          t = audioBus.currentTime + i * 0.089
        o.type = 'sine'
        o.frequency.setValueAtTime(hz, t)
        v.gain.setValueAtTime(0.0001, t)
        v.gain.exponentialRampToValueAtTime(0.042, t + 0.009)
        v.gain.exponentialRampToValueAtTime(0.0001, t + (notes.length > 1 ? 0.28 : 0.095))
        o.connect(v).connect(audioBus.destination)
        o.start(t)
        o.stop(t + 0.31)
      })
    } catch {
      // Audio may be unavailable on a locked or muted device.
    }
  }
  function soundIcon() {
    const b = $('sound')
    b.innerHTML = vector(
      'M4 9h4l6-5v16l-6-5H4z ' + (quiet ? 'M17 10l5 5m0-5-5 5' : 'M17 8q4 4 0 8m3-11q6 7 0 14'),
    )
    b.title = b.ariaLabel = quiet ? '开启音效' : '关闭音效'
  }

  function greeting() {
    const tips = {
      wheat: '金色的麦穗压弯腰啦，先收一把吧！',
      egg: '听，团团在叫。鸡舍里有东西等你。',
      orders: '小船在等早餐篮，点开今日手账吧。',
      fish: '我看见码头有鱼！换个天色，还有别的鱼呢。',
    }
    const text = tips[progress()[0]] || hint() + '。我在这里等你！'
    $('birdTalk').textContent = text
    clearTimeout(greeting.hide)
    greeting.hide = setTimeout(() => ($('birdTalk').textContent = ''), 4300)
  }
  function placeGuide(pts) {
    const pin = $('guide'),
      pt = pts.skipper
    if (!pt || journey) return
    const x = (innerWidth * pt[0]) / 100,
      y = (innerHeight * pt[1]) / 100
    pin.hidden = x < 25 || x > innerWidth - 25 || y < 90 || y > innerHeight - 114
    pin.style.left = x + 'px'
    pin.style.top = y + 'px'
    $('birdTalk').style.left = Math.max(109, Math.min(innerWidth - 109, x)) + 'px'
    $('birdTalk').style.top = y - 48 + 'px'
  }
  const expiresIn = (g) => g.validHours ?? g.days * 24
  const bakingTime = () => (rules.bake % 60 ? rules.bake + ' 分钟' : rules.bake / 60 + ' 小时')
  const cruise = (i) => [0.05, rules.wood, rules.seed][i]
  const welcome = () =>
    rules.message
      ? '<div class="radio">' + icon('parcel') + '<span>' + esc(rules.message) + '</span></div>'
      : ''
  function targetCard(used) {
    let first
    for (const [i, g] of goods.entries()) {
      if (g.kind !== 'ticket' || !g.on) continue
      first ??= g
      if (!cardBlock(g, i, used)) return g
    }
    return first
  }
  // 目录只追加或下架，价格、型号、名称变化不会刷新商品购买次数。
  function remaining(g, i = goods.indexOf(g)) {
    return g.limit ? Math.max(0, g.limit - (s.bought?.[i] || 0)) : Infinity
  }
  function allowance(g, i) {
    return g.limit ? '<br>本商品本周剩 ' + remaining(g, i) + ' / ' + g.limit + ' 次' : ''
  }
  function cardBlock(g, i, used = weekUsed()) {
    if (!rules.exchange) return '兑换暂停'
    if (g.rate === 5 && used >= rules.weekly) return '本周已满'
    if (!remaining(g, i)) return '本周限购'
    if (!g.stock) return '已售罄'
    if (g.overBudget) return '周预算已满'
    return ''
  }
  function towards(used = weekUsed()) {
    const g = targetCard(used)
    if (!g) return ''
    const reason = cardBlock(g, undefined, used),
      gap = Math.max(0, g.price - s.pts),
      orders = Math.ceil(gap / rules.payout)
    const verdict = reason || (gap ? '还差 ' + gap + ' 分 · ' + orders + ' 单' : '已攒够，去商店兑换')
    return (
      '<div class="towards"><b>' +
      esc(g.name) +
      '</b><span>' +
      verdict +
      '</span><progress max="' +
      g.price +
      '" value="' +
      Math.min(g.price, s.pts) +
      '"></progress><small>' +
      s.pts +
      ' 积分 / 需要 ' +
      g.price +
      ' 积分</small></div>'
    )
  }
  function toDo() {
    const [key, text] = progress()
    if (key === 'wheat' || key === 'egg') return ['gather', '一键收下成熟的农产']
    if (key === 'harbor' && text.includes('海星')) return ['hunt', '去海边找三颗海星']
    if (key === 'orders') return [key, '交一单，赚 ' + rules.payout + ' 分']
    return [key, text]
  }
  function daily() {
    const [, title] = toDo()
    const upcoming = [
      ['面包出炉', s.oven?.end],
      ['探险船到港', s.trip?.end],
      ['寻宝奖励刷新', s.tideEnd],
      ...Object.keys(names)
        .filter((k) => !full(k))
        .map((k) => [names[k] + '成熟', s.due[k]]),
    ]
      .filter(([, end]) => Number.isFinite(end) && end > s.t)
      .sort((u, v) => u[1] - v[1])
    const soon = upcoming[0]?.[1],
      when = upcoming
        .filter(([, end]) => Math.abs(end - soon) < 0.002)
        .map(([label]) => label)
        .join('、')
    const row = soon
      ? '<p class="returnTime">下次回来　<b>' +
        time(soon) +
        '</b><br>' +
        when +
        ' · 还有 ' +
        clocked(soon) +
        '</p>'
      : ''
    openBox(
      '今日手账',
      welcome() +
        crewCard(
          0,
          '有货就能继续交，每单 ' + rules.payout + ' 分。积分可以一直存，换券时再看本周剩余次数。',
        ) +
        '<div class="dailyHead"><b>今天已交 ' +
        s.done +
        ' 单</b><span>已赚 ' +
        (s.earned || 0) +
        ' 分</span></div>' +
        btn('dailyGo', title + '　›') +
        row +
        towards() +
        '<div class="rowB">' +
        btn('help', '玩法指南', 'line') +
        btn('shop', '去商店', 'line') +
        '</div>',
    )
  }
  const fishNames = ['橘尾鲷', '青鳍鲭', '金斑鲈', '珊瑚鲷', '暮光鳐', '红帆鲷', '月纹鲳', '星点鲈', '蓝焰鳍']
  let lineTimer = null,
    casting = false,
    hook = null
  function fishPanel(text) {
    clearTimeout(lineTimer)
    clearTimeout(hook)
    casting = false
    const found = Object.keys(s.fish).length
    $('waters').innerHTML =
      '<div class="rowB"><strong>' +
      tides[phase()] +
      '海钓 · ' +
      found +
      '/9</strong>' +
      btn('unfish', '回岛', 'line') +
      '</div><div id="catch" aria-live="polite">' +
      (text || '抛竿，等浮漂咬钩时点「提竿」') +
      '</div><div class="rowB">' +
      btn('book', '鱼类图鉴', 'line') +
      btn('cast', '抛竿' + (s.bait ? ' · 鱼饵 ×' + s.bait : '')) +
      '</div>'
  }
  function fishAction(a) {
    if (a === 'fish') {
      $('notice').textContent = ''
      box.close()
      fishMode = true
      $('play').hidden = true
      $('waters').hidden = false
      w?.aim(-0.26, 0.41, 1.13)
      if (s.reelEnd > s.t) return fishAction('cast')
      fishPanel()
    }
    if (a === 'unfish') {
      fishMode = false
      $('play').hidden = false
      $('waters').hidden = true
      clearTimeout(lineTimer)
      clearTimeout(hook)
      casting = false
      w?.aim()
    }
    if (a === 'book' && !casting) {
      openBox(
        '海钓图鉴 · ' + Object.keys(s.fish).length + '/9',
        note(
          '晴天、晚霞、月夜各有三种鱼。回岛点左上角时间换光线。烤面包可得鱼饵，延长提竿时间。钓鱼不限次数，不消耗积分。',
        ) +
          ['晴天', '晚霞', '月夜']
            .map(
              (t, j) =>
                '<h3>' +
                t +
                '</h3><div class="fishlist">' +
                fishNames
                  .slice(3 * j, 3 * j + 3)
                  .map(
                    (f, i) =>
                      '<div>' +
                      icon('fish' + (j * 3 + i)) +
                      '<b>' +
                      (s.fish[f] ? f : '未发现') +
                      '</b><p>' +
                      (s.fish[f] ? s.fish[f] + ' 厘米' : '—') +
                      '</p></div>',
                  )
                  .join('') +
                '</div>',
            )
            .join(''),
      )
    }
    if (a === 'cast' && fishMode && !casting) {
      casting = true
      const biteDelay = Math.max(0, s.bite - s.t)
      const windowLeft = Math.max(0, s.reelEnd - Math.max(s.t, s.bite))
      $('waters').innerHTML =
        '<div class="rowB"><strong>码头海钓</strong>' +
        btn('unfish', '回岛', 'line') +
        '</div><div id="catch" role="status">水面荡开了波纹，等鱼咬钩…</div>' +
        btn('reel', '等待咬钩…', 'btn reel', true)
      lineTimer = setTimeout(() => {
        if (!fishMode || !casting) return
        const el = $('waters').querySelector('[data-do="reel"]')
        playCue('bite')
        $('catch').textContent = '咬钩了！现在提竿'
        el.disabled = false
        el.textContent = '提竿！'
        el.classList.add('bite')
        hook = setTimeout(() => fishPanel('鱼溜走了。再来一次吧。'), windowLeft * 3600000)
      }, biteDelay * 3600000)
    }
  }
  function schedule() {
    clearTimeout(alarm)
    if (document.hidden) return
    const next = [
      s.t + (1 - ((s.t * 60) % 1)) / 60,
      ...Object.values(s.due),
      s.oven?.end,
      s.trip?.end,
      s.tideEnd,
      s.until,
    ].filter((t) => t > s.t + 1e-9)
    const ms = Math.max(100, Math.ceil((Math.min(...next) - s.t) * 3600000) + 30)
    const timer = [s.oven?.end, s.trip?.end].some((t) => t > s.t && t - s.t <= 0.085)
    alarm = setTimeout(() => refreshClock(), timer ? Math.min(1000, ms) : ms)
  }
  async function refreshClock(resumed = false) {
    if (document.hidden) return
    const before = s.t
    tick()
    const elapsed = (t) => t > before && t <= s.t
    // No server heartbeat. Refresh only when there may be new authoritative state.
    const rollover = Math.floor(before / 24) !== day()
    const harvest = before < s.until && Object.values(s.due).some(elapsed)
    if (!pending && (rollover || harvest || resumed)) {
      const prior = s
      try {
        const { data } = await apiClient.get('/ranch', { signal })
        if (signal.aborted || pending || prior !== s) return
        if (data.shopVersion !== shopVersion && box.open && activeBox === '确认兑换') {
          box.close()
          msg('商品已更新，请重新确认价格')
        }
        receive(data)
        if (fishMode && !box.open && resumed) fishAction('fish')
      } catch {
        if (signal.aborted) return
        msg('暂时无法同步，重新进入牧场后可查看最新进度')
      }
    }
    if (
      !resumed &&
      !harvest &&
      Math.floor(before * 60) === Math.floor(s.t * 60) &&
      ![s.oven?.end, s.trip?.end, s.until, s.tideEnd, ...Object.values(s.due)].some(elapsed)
    ) {
      for (const el of root.querySelectorAll('[data-due]')) el.textContent = left(Number(el.dataset.due))
      for (const [key, job] of [
        ['mill', s.oven],
        ['harbor', s.trip],
      ]) {
        if (!job || job.end <= s.t) continue
        const el = $('spots').querySelector('[data-do="' + key + '"]'),
          label = left(job.end)
        el.title = el.ariaLabel = el.querySelector('span').textContent = label
      }
      schedule()
      return
    }
    if (journey?.map && (resumed || elapsed(s.trip?.end))) {
      drawMap()
      if (box.open && box.querySelector('[data-do="gateGo:0"]')) port(0)
    }
    if (box.open) {
      if (activeBox === '海风磨坊') mill()
      if (activeBox === '风屿码头') harbor()

      if (activeBox === '牧场商店') shop()
      if (activeBox === '今日手账') daily()
    }
    render(false)
  }
  document.addEventListener(
    'visibilitychange',
    () => {
      if (document.hidden) {
        clearTimeout(alarm)
        if (fishMode && casting) fishPanel('回到海边后继续钓鱼')
      } else refreshClock(true)
    },
    { signal },
  )
  function render(wake = true) {
    if (wake) resume()
    schedule()
    if (journey) {
      if (w) {
        w.state(scene())
        locateGarden(anchors)
      } else if (atlas) {
        lastFlat = ''
        ++token
        flatGarden()
      }
      return
    }
    const tone = phase(),
      deliver = pair() || s.items.milk
    $('farm').dataset.tone = tone
    $('clock').innerHTML =
      pen(['sun', 'dusk', 'moon'][tone]) +
      '<span>' +
      time(s.t).replace('天 ', '天 &nbsp; ') +
      '</span><i></i>' +
      ['晴', '晚霞', '月夜'][tone]
    $('score').innerHTML = icon('coin') + '<big>' + s.pts + '</big><span>积分</span>'
    profile()
    errand()
    track()
    soundIcon()
    const pin = (k, label, cls = '') =>
      '<button class="pin ' +
      cls +
      '" data-do="' +
      k +
      '" aria-label="' +
      label +
      '" title="' +
      label +
      '">' +
      icon(k === 'mill' ? 'bread' : k === 'harbor' ? 'skiff' : k) +
      '<span>' +
      label +
      '</span></button>'
    const gather = (k) =>
      ready(k)
        ? pin(k, full(k) ? '满仓' : '收' + { egg: '蛋', milk: '奶', wheat: '麦' }[k])
        : pin(k, left(s.due[k]).replace(' 时', 'h').replace(' 分', 'm'), 'tiny')
    $('spots').innerHTML =
      gather('egg') +
      gather('wheat') +
      (s.cow ? gather('milk') : goods[1].on ? pin('land', '扩建', 'build') : '') +
      pin('mill', s.oven ? (ovenDone() ? '出炉' : left(s.oven.end)) : '磨坊', ovenDone() ? 'go' : '') +
      pin(
        'harbor',
        s.trip ? (returned() ? '接船' : left(s.trip.end)) : '码头',
        returned() || (!s.cape && s.total >= 2 && !s.trip) ? 'go' : 'build',
      )
    $('dock').innerHTML = [
      ['orders', '订单'],
      ['bag', '仓库'],
      ['sail', '出海'],
      ['store', '商店'],
      ['ticket', '卡包'],
    ]
      .map(([k, label]) =>
        btn(
          k === 'store' ? 'shop' : k === 'sail' ? 'harbor' : k,
          icon(k === 'sail' ? 'skiff' : k) +
            '<span>' +
            label +
            '</span>' +
            (k === 'orders' && deliver ? '<b class="flag"></b>' : ''),
          '',
        ),
      )
      .join('')
    locate(anchors)
    if (w) w.state(scene())
    else flatScene()
  }
  function menu() {
    openBox(
      '岛屿手册',
      note('经营进度随账号保存。未拍照的摆法只在本次游玩保留。') +
        prod('hen', '怎么玩', '收货、试航、烘焙、寻宝和海钓。', btn('help', '查看', 'line')) +
        prod('bag', '我的卡包', '在活动中心激活已兑换的卡券。', btn('ticket', '前往', 'line')) +
        (w
          ? prod(
              'bot',
              saveMode ? '省电模式' : '动态模式',
              saveMode ? '只在操作时更新画面。' : '静置 15 秒、切到后台或打开面板时暂停。',
              btn('power', saveMode ? '开动态' : '开省电', 'line'),
            )
          : note('当前设备使用静景模式。可以正常经营和拍照。')),
    )
  }
  function inv() {
    return (
      '<div class="stats">' +
      Object.keys(names)
        .filter((k) => s.cow || k !== 'milk')
        .map((k) => '<span>' + icon(k) + ' ' + names[k] + ' ' + s.items[k] + ' / 12</span>')
        .join('') +
      '</div>'
    )
  }
  function orders() {
    const meal = pair(),
      milk = s.items.milk >= 1
    openBox(
      '集市订单 · 今日 ' + s.done + ' 单',
      crewCard(
        1,
        s.done >= 2 ? '有多少货就送多少，集市今天还收！' : '早餐铺开门啦！捡鸡蛋、收麦子，给我送一篮吧。',
      ) +
        inv() +
        note('每单 +' + rules.payout + ' 分，交单不限次。今天已赚 ' + s.earned + ' 分。', true) +
        prod(
          'egg',
          '早餐铺 · 蛋麦篮',
          '鸡蛋 ×2 ＋ 麦子 ×1',
          btn('meal', meal ? '交单 +' + rules.payout : '待收获', 'btn', !meal),
        ) +
        (s.cow
          ? prod(
              'milk',
              '咖啡馆 · 鲜奶',
              '牛奶 ×1，也可以连续送',
              btn('dairy', milk ? '交单 +' + rules.payout : '待收获', 'btn', !milk),
            )
          : '') +
        (!meal && !milk && Object.keys(names).some((k) => ready(k) && !full(k))
          ? btn('gather', '收获成熟农产')
          : '') +
        '<div class="rowB">' +
        btn('close', '返回牧场', 'line') +
        btn('shop', '去商店', 'line') +
        '</div>',
    )
  }
  function bag() {
    openBox(
      '我的仓库',
      inv() +
        btn('gather', '收获全部成熟产物', 'line', !Object.keys(names).some((k) => ready(k) && !full(k))) +
        note('每种最多存 12 份，满仓时保留成熟产物，等你取走。') +
        prod(
          'wheat',
          '麦田加速肥 ×' + s.feed,
          '立即催熟一块生长中的麦田。',
          btn('fert', '使用', 'btn', !s.feed || ready('wheat')),
        ) +
        prod(
          'bot',
          '收获小管家',
          s.until > s.t ? '工作至 ' + time(s.until) : '离线自动收获，订单由你自己交。',
          s.until > s.t ? '' : btn('shop', '去商店', 'line'),
        ) +
        '<div class="rowB">' +
        btn('mill', '去磨坊', 'line') +
        btn('orders', '查看订单') +
        '</div>',
    )
  }
  function desc(g) {
    return g.kind === 'ticket'
      ? esc(g.model) +
          ' · ' +
          g.rate +
          ' 折 · 最高减 $' +
          g.cap +
          '<br>' +
          expiresIn(g) +
          ' 小时内激活 · 持续 ' +
          g.hours +
          ' 小时 · 余 ' +
          g.stock +
          ' 张'
      : g.kind === 'land'
        ? '永久解锁奶牛场。每 8 小时出 1 瓶奶，可单独交一单。'
        : g.kind === 'bot'
          ? '自动收麦、捡蛋和收奶，持续 7 天。再买可续期。'
          : '单次道具，使用后麦子立即成熟。'
  }
  function why(g, i = goods.indexOf(g), used) {
    if (!g || !g.on) return '暂未上架'
    if (g.kind === 'ticket') {
      const block = cardBlock(g, i, used)
      if (block) return block
    } else if (remaining(g, i) === 0) return '本周限购'
    if (g.kind === 'land' && s.cow) return '已扩建'
    return g.price > s.pts ? '差 ' + (g.price - s.pts) + ' 分' : ''
  }
  function shop() {
    const used = weekUsed()
    openBox(
      '牧场商店',
      '<div class="rowB"><span class="price">' +
        icon('coin') +
        s.pts +
        ' 积分</span><small>本周五折卡 ' +
        used +
        ' / ' +
        rules.weekly +
        '</small></div>' +
        welcome() +
        towards(used) +
        goods
          .map((g, i) => {
            if (!g.on) return ''
            const reason = why(g, i, used)
            return prod(
              g.kind,
              esc(g.name),
              desc(g) + allowance(g, i) + (reason ? '<br><b>' + g.price + ' 积分</b>' : ''),
              btn('buy:' + i, reason || g.price + ' 分', 'btn', !!reason),
            )
          })
          .join('') +
        note('积分不清零。五折卡跨模型合计每周 ' + rules.weekly + ' 张，周一零点刷新。'),
    )
  }
  function ask(i) {
    const g = goods[i]
    if (!g || !g.on) return msg('该商品暂未上架')
    const reason = why(g)
    openBox(
      '确认兑换',
      prod(g.kind, esc(g.name), desc(g) + allowance(g)) +
        note(
          reason
            ? '需要 ' + g.price + ' 积分 · ' + reason
            : '花费 ' + g.price + ' 积分，剩余 ' + (s.pts - g.price) + ' 积分。',
          !reason,
        ) +
        '<div class="rowB">' +
        btn('shop', '返回商店', 'line') +
        btn('pay:' + i, reason || '确认兑换', 'btn', !!reason) +
        '</div>',
    )
  }

  // Writes only carry an action and the version the player saw. Never upload a save.
  const writes = new Set([
    'egg',
    'wheat',
    'milk',
    'gather',
    'sail',
    'claim',
    'meal',
    'dairy',
    'bake',
    'serve',
    'construct',
    'fert',
    'cast',
    'reel',
    'unlock',
    'found',
    'barter',
    'takeShot',
    'pickFace',
    'pay',
    'stars',
  ])
  const panels = {
    daily,
    menu,
    shop,
    orders,
    bag,
    mill,
    harbor,
    friends: residents,
    buy: ask,
    land: () => ask(1),
    port,
    memories: album,
    weekly,
    close: () => box.close(),
    ticket: () => navigate(true),
    exit: () => navigate(false),
  }

  function result(a, i, before, button) {
    switch (a) {
      case 'pickFace':
        return residents()
      case 'cast':
        return fishAction('cast')
      case 'reel': {
        const index = fishNames.findIndex((k) => s.fish[k] > (before.fish[k] || 0))
        return fishPanel(
          index < 0
            ? '钓到了！这次没有打破纪录。'
            : icon('fish' + index) + ' ' + fishNames[index] + ' · ' + s.fish[fishNames[index]] + ' 厘米',
        )
      }
      case 'stars':
        return tide('find', i)
      case 'barter':
        return port(region)
      case 'found':
        return buildLand(i)
      case 'unlock':
        showMap()
        return port(i)
      case 'takeShot':
        return photograph(!!before.journal.photos[journey.id])
      case 'pay': {
        const g = goods[i],
          ticket = g.kind === 'ticket'
        return openBox(
          '兑换成功',
          prod(g.kind, esc(g.name), '已扣 ' + g.price + ' 分，剩余 ' + s.pts + ' 分') +
            (ticket
              ? note('已放入活动中心的卡包。请在 ' + g.validHours + ' 小时内激活。', true) +
                btn('ticket', '前往卡包')
              : '') +
            btn('close', '回牧场', 'line'),
        )
      }
    }
    if (a === 'gather' && box.open && activeBox.startsWith('集市订单')) return orders()
    box.close()
    if (a === 'meal' || a === 'dairy') {
      resume()
      w?.ship()
      return msg('送货成功！ +' + rules.payout + ' 积分 · 今日已赚 ' + s.earned + ' 分')
    }
    if (a === 'sail') return msg(routes[i][0] + ' · ' + (i ? cruise(i) + ' 小时' : '3 分钟') + '后接船')
    if (a === 'claim') {
      w?.aim()
      return msg(
        ['主岛灯塔亮了，已解锁第 1 岛「灯塔花园」', '松木湾归航 · 木料 +1', '花种岛归航 · 花种 +1'][before.trip.i],
      )
    }
    if (a === 'gather')
      return msg(
        '已收到 ' +
          Object.keys(names)
            .filter((k) => s.items[k] > before.items[k])
            .map((k) => names[k] + ' ×' + (s.items[k] - before.items[k]))
            .join('、'),
      )
    if (Object.hasOwn(names, a)) {
      fly(button, a)
      return msg(names[a] + '已入仓')
    }
    msg(
      {
        construct: '奶牛入住，8 小时后收奶',
        bake: '面包入炉，' + (s.bakes ? bakingTime() : '1 分钟') + '后出炉',
        serve: '野餐结束 · 鱼饵 +1',
        fert: '麦子熟了，去收获吧',
      }[a],
    )
  }
  async function submit(action, i, button) {
    const before = s
    const index =
      action === 'barter' ? region : action === 'takeShot' ? journey.id : action === 'reel' ? phase() : i || 0
    const photo = action === 'takeShot' ? journey.v : undefined
    pending = true
    host.setAttribute('aria-busy', 'true')
    try {
      const { data } = await apiClient.post(
        '/ranch/actions',
        { action, index, photo, version, shopVersion },
        { signal },
      )
      if (signal.aborted) return
      receive(data)
      result(action, i, before, button)
      if (!saveMode && s.pts > before.pts)
        $('score').animate([{ scale: 1 }, { scale: 1.16 }, { scale: 1 }], { duration: 430 })
    } catch (error) {
      if (signal.aborted) return
      try {
        const { data } = await apiClient.get('/ranch', { signal })
        if (signal.aborted) return
        receive(data)
      } catch {
        if (!signal.aborted)
          openBox('无法同步牧场', note('请重新进入牧场核对进度。') + btn('exit', '返回活动中心'))
        return
      }
      if (fishMode) fishPanel()
      openBox(
        '请核对最新进度',
        note(esc(extractApiErrorMessage(error, '请求未确认，已同步最新进度，请核对后再操作。'))) +
          btn('close', '知道了'),
      )
    } finally {
      pending = false
      host.removeAttribute('aria-busy')
    }
  }
  root.addEventListener(
    'click',
    async (e) => {
      const button = e.target.closest('[data-do]')
      if (!button || button.disabled || pending) return
      let [a, j] = button.dataset.do.split(':'),
        i = Number(j)
      tick()
      if (a === 'dailyGo') {
        a = toDo()[0]
        box.close()
      }
      if (a === 'cast' && s.reelEnd > s.t) return fishAction('cast')
      if (Object.hasOwn(names, a)) {
        if (full(a)) return msg(names[a] + '仓位不足，先去交单或使用库存')
        if (!ready(a)) return msg(names[a] + '还要 ' + left(s.due[a]) + ' 才能收获')
      }
      if (a === 'sound') quiet = !quiet
      if (e.isTrusted)
        playCue(
          ['meal', 'dairy', 'takeShot', 'claim', 'found', 'reel', 'pay'].includes(a)
            ? 'win'
            : ['gather', 'egg', 'milk', 'wheat', 'find', 'serve', 'cell'].includes(a)
              ? 'get'
              : a === 'sail'
                ? 'sail'
                : 'tap',
        )
      if (a === 'greet') return greeting()
      $('birdTalk').textContent = ''
      if (a === 'friends') $('profile').classList.remove('newFriend')
      if (Object.hasOwn(panels, a)) return panels[a](i)
      if (a === 'find' && !practice && (picked | (1 << i)) === 7) a = 'stars'
      const before = unlocked()
      if (writes.has(a)) {
        await submit(a, i, button)
        if (signal.aborted) return
        if (unlocked() > before) $('profile').classList.add('newFriend')
      } else {
        islandClick(a, i)
        fishAction(a)
        tide(a, i)
        if (a === 'power') {
          saveMode = !saveMode
          box.close()
          msg(saveMode ? '省电模式' : '动态模式')
        }
        if (a === 'phase') light = (phase() + 1) % 3
        if (a === 'photo' || a === 'back') camera(a === 'photo')
        if (a === 'save') save()
        if (a === 'plus' || a === 'minus' || a === 'focus') {
          zoomKey(a)
          return
        }
        if (a === 'help')
          return openBox(
            '今天从这里开始',
            prod('egg', '① 捡鸡蛋，收麦子', '开局各 4 份，每 4 小时产 2 份，最多留两批。') +
              prod(
                'orders',
                '② 去集市交单',
                '每次 2 枚蛋和 1 份麦子，或 1 瓶奶。有货就能交，每单 ' + rules.payout + ' 分。',
              ) +
              prod(
                'bread',
                '③ 烤面包，招待访客',
                '第一炉等 1 分钟，之后每炉 ' + bakingTime() + '。点风车旁的面包。',
              ) +
              prod(
                'sail',
                '④ 去码头',
                '交完 2 单去试航，3 分钟后接船点亮主岛灯塔。累计交 6 单后，每天交 2 单就能远航一次。',
              ) +
              prod('store', '⑤ 用积分换东西', '换券、扩地或雇管家，没用完的积分永久保留。') +
              prod(
                'light',
                '⑥ 群岛来信',
                '海图最上方是你的主岛。试航接船后解锁第 1 岛，每岛任选两封回信，集齐材料建地标，再按任务解锁下一岛。',
              ) +
              note(
                '拖动画面转动海岛，双指或滚轮缩放。点左上时间切换光线。每周一北京时间零点重置限购。经营进度随账号保存。',
              ) +
              btn('close', '回牧场'),
          )
      }
      render()
    },
    { signal },
  )
  function fly(from, k) {
    if (saveMode) return
    const end = root.querySelector('nav [data-do="bag"]').getBoundingClientRect(),
      r = from.getBoundingClientRect()
    for (let n = 0; n < count[k]; n++) {
      const item = document.createElement('img')
      item.src = images[k]
      item.className = 'flying'
      item.style.left = r.x + r.width / 2 - 18 + 'px'
      item.style.top = r.top - 10 + 'px'
      root.append(item)
      const dx = end.left + end.width / 2 - r.x - r.width / 2,
        dy = end.top - r.y + 20
      const anim = item.animate(
        [
          { transform: 'translateY(0) scale(.6)' },
          { transform: 'translate(' + (n ? 15 : -15) + 'px,-43px) scale(1.15)', offset: 0.32 },
          { transform: 'translate(' + dx + 'px,' + dy + 'px) scale(.4)', opacity: 0 },
        ],
        { duration: 680, delay: n * 90, easing: 'ease-out', fill: 'both' },
      )
      anim.onfinish = () => item.remove()
    }
  }
  const canvas = $('ocean'),
    flat = $('flat')
  let atlas,
    w = null,
    token = 0,
    lastFlat = ''
  try {
    if (
      canvas.getContext('webgl2', {
        powerPreference: 'low-power',
        antialias: true,
        preserveDrawingBuffer: true,
      })
    )
      w = world(canvas, signal)
  } catch (err) {
    console.warn(err.message)
  }
  function resume() {
    w?.live(!saveMode && !box.open)
  }
  async function useFlat() {
    w?.live(false)
    w = null
    $('guide').hidden = true
    canvas.hidden = true
    flat.hidden = false
    $('tools').hidden = true
    atlas = (await import('./coast-atlas.json')).default
    if (signal.aborted) return
    flat.width = atlas.width
    flat.height = atlas.height
    flatScene()
  }
  async function flatScene() {
    if (!atlas) return
    if (journey) {
      lastFlat = ''
      ++token
      flatGarden()
      return
    }
    flat.hidden = false
    if (flat.width !== atlas.width || flat.height !== atlas.height) {
      flat.width = atlas.width
      flat.height = atlas.height
    }
    flat.style.maskImage = ''
    const state = scene(),
      layer = atlas.layers[state.phase]
    const f = Math.min((innerWidth * 1.24) / atlas.width, innerHeight / atlas.height)
    flat.style.width = atlas.width * f + 'px'
    flat.style.height = atlas.height * f + 'px'
    locate(
      Object.fromEntries(
        Object.entries(atlas.pos).map(([k, [x, y]]) => [
          k,
          [50 + ((x - 50) * atlas.width * f) / innerWidth, 50 + ((y - 50) * atlas.height * f) / innerHeight],
        ]),
      ),
    )
    const hash = JSON.stringify(state)
    if (hash === lastFlat) return
    lastFlat = hash
    const id = ++token
    const parts = [
      [0, 0, layer.base],
      ...[
        'wheat',
        'egg',
        'bot',
        state.milk ? 'milk' : 'cow',
        state.egret && state.cape ? 'egret' : 'cape',
        'rabbit',
        'flags',
        'bread',
        'atSea',
        'fishing',
      ]
        .filter((k) => state[k])
        .map((k) => layer[k]),
    ]
    const imgs = await Promise.all(
      parts.map(async ([x, y, src]) => {
        const img = new Image()
        img.src = src
        await img.decode()
        return [img, x, y]
      }),
    )
    if (id === token) for (const args of imgs) flat.getContext('2d').drawImage(...args)
  }
  function zoomKey(a) {
    if (a === 'focus') w?.view()
    if (a === 'plus' || a === 'minus') w?.move(0, 0, a === 'plus' ? 1.14 : 1 / 1.14)
  }
  function camera(v) {
    photo = v
    $('play').hidden = v
    $('camera').hidden = !v
    $('veil').hidden = v
    $('notice').textContent = ''
  }
  function save() {
    const link = document.createElement('a')
    link.download = journey
      ? '风屿牧场-' + journey.task.title + '.png'
      : '风屿牧场-' + (day() + 1) + '-' + ['晴天', '晚霞', '月夜'][phase()] + '.png'
    link.href = (w ? canvas : flat).toDataURL('image/png')
    link.click()
  }
  const points = new Map()
  let velocity = [0, 0, 1],
    dragFrame = 0
  function move(dx = 0, dy = 0, f = 1) {
    velocity[0] += dx
    velocity[1] += dy
    velocity[2] *= f
    if (!dragFrame)
      dragFrame = requestAnimationFrame(() => {
        w?.move(...velocity)
        velocity = [0, 0, 1]
        dragFrame = 0
      })
  }
  function distance() {
    const [a, b] = points.values()
    return Math.hypot(a.x - b.x, a.y - b.y) || 1
  }
  canvas.onpointerdown = (e) => {
    if (e.button !== 0 || journey) return
    canvas.setPointerCapture(e.pointerId)
    points.set(e.pointerId, e)
    resume()
  }
  canvas.onpointermove = (e) => {
    const last = points.get(e.pointerId)
    if (!last) return
    const dist = points.size === 2 ? distance() : 0
    points.set(e.pointerId, e)
    if (points.size === 1) move((last.x - e.x) * 0.007, (e.y - last.y) * 0.004)
    if (dist) move(0, 0, distance() / dist)
  }
  canvas.onlostpointercapture = (e) => points.delete(e.pointerId)
  canvas.addEventListener(
    'wheel',
    (e) => {
      if (!e.ctrlKey && !journey) {
        e.preventDefault()
        move(0, 0, Math.exp(-e.deltaY * 0.0012))
      }
    },
    { passive: false },
  )
  document.addEventListener(
    'keydown',
    (e) => {
      if (box.open || pending) return
      if (journey) {
        if (e.key === 'Escape') {
          if (journey.map) homePort()
          else showMap()
          render()
        }
        return
      }
      if (e.key === 'Escape' && hunting) {
        tide('isle')
        render()
        return
      }
      if (e.key === 'Escape' && photo) camera(false)
      if (e.key === 'Escape' && fishMode) {
        fishAction('unfish')
        render()
      }
      if (e.key.startsWith('Arrow')) {
        e.preventDefault()
        move({ ArrowLeft: 0.17, ArrowRight: -0.17 }[e.key], { ArrowUp: 0.065, ArrowDown: -0.065 }[e.key])
      }
      if (['+', '=', '-', '0'].includes(e.key))
        zoomKey(e.key === '0' ? 'focus' : e.key === '-' ? 'minus' : 'plus')
    },
    { signal },
  )
  $('tools').innerHTML = ['plus', 'minus', 'focus']
    .map(
      (k, i) =>
        '<button data-do="' +
        k +
        '" aria-label="' +
        ['放大', '缩小', '回正'][i] +
        '" title="' +
        ['放大', '缩小', '回正'][i] +
        '">' +
        pen(k) +
        '</button>',
    )
    .join('')
  canvas.addEventListener('webglcontextlost', () => {
    if (signal.aborted) return
    useFlat()
    msg('已切换到静景，继续经营吧')
  })
  box.addEventListener('close', () => {
    if (!box.open) {
      box.classList.remove('opsMode')
      activeBox = ''
      resume()
    }
  })
  box.addEventListener('click', (e) => {
    if (e.target === box) {
      const r = box.getBoundingClientRect()
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) box.close()
    }
  })
  window.addEventListener('resize', () => (w ? w.resize() : flatScene()), { signal })
  signal.addEventListener(
    'abort',
    () => {
      for (const t of [timer, alarm, hook, lineTimer, greeting.hide]) clearTimeout(t)
      cancelAnimationFrame(dragFrame)
      audioBus?.close()
      root.replaceChildren()
    },
    { once: true },
  )
  if (w) w.on(locate)
  else useFlat()
  render()
}
