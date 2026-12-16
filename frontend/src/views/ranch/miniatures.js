// Reserve the same space for the home island above both map renderers.
export const mapTop = (h) => Math.max(49, Math.min(h * 0.15, 136)) + 28

// Miniatures are built on first visit. Reuse the same meshes while arranging the garden.
export function createIsles({ T, group, box, oval, cyl, bake, egret, rabbit, cow, boat, basket, flowers }) {
  const pi = Math.PI,
    tau = 2 * pi,
    white = 0xfff3d5,
    gold = 0xffba32,
    red = 0xed5946,
    blue = 0x167880,
    wood = 0xa96639,
    tan = 0xe8ae64,
    bark = 0x6c4028,
    dark = 0x183e40,
    water = 0x3bd4de
  const shore = new T.Group(),
    chart = group(shore),
    garden = group(shore),
    board = group(garden),
    props = group(garden),
    tiles = group(garden)
  const dot = (g, x, y, z, r, c) => oval(g, x, y, z, r, r, r, c, true)
  const models = new Map()
  function make(g, k, wet = false) {
    const original = { egret, bunny: rabbit, cow, ship: boat, hamper: basket, lily: flowers }[k]
    if (original) {
      const o = original.clone()
      g.add(o)
      o.position.set(0, 0, 0)
      o.rotation.set(0, k === 'ship' ? -0.4 : 0.32, 0)
      o.visible = true
      o.scale.setScalar({ egret: 0.9, bunny: 0.96, ship: 0.74, cow: 0.82, lily: 1.06 }[k] || 1)
      return
    }
    if (k === 'tower' || k === 'lamp' || k === 'lamp2') {
      const tower = k === 'tower'
      for (let i = 0; i < 4; i++)
        cyl(
          g,
          0,
          0.2 + 0.34 * i,
          0,
          tower ? 0.52 - 0.05 * i : 0.074,
          tower ? 0.57 - 0.05 * i : 0.09,
          0.35,
          tower ? (i % 2 ? red : white) : bark,
        )
      cyl(g, 0, 1.4, 0, 0.49, 0.42, 0.15, dark)
      cyl(g, 0, 1.72, 0, 0.34, 0.34, 0.55, 'lamp')
      for (let i = 0; i < 5; i++)
        cyl(g, 0.35 * Math.sin((i * tau) / 5), 1.7, 0.35 * Math.cos((i * tau) / 5), 0.032, 0.038, 0.58, wood)
      cyl(g, 0, 2.15, 0, 0.06, 0.55, 0.46, k === 'lamp2' ? blue : red)
      dot(g, 0, 2.43, 0, 0.1, gold)
      if (tower) box(g, 0, 0.31, 0.53, 0.32, 0.54, 0.09, blue, 0.04)
      else cyl(g, 0, 0.12, 0, 0.24, 0.27, 0.24, blue)
    } else if (['barn', 'cabin', 'mill', 'glass'].includes(k)) {
      const c = k === 'barn' ? red : k === 'glass' ? 0x7be0cf : blue
      box(g, 0, 0.61, 0, 1.46, 1.21, 1.22, k === 'glass' ? 0xadf4e7 : white, 0.045)
      for (let d of [-1, 1]) {
        box(g, d * 0.396, 1.38, 0, 1.05, 0.17, 1.57, c, 0.033).rotation.z = -d * 0.59
        box(g, d * 0.51, 0.78, 0.63, 0.27, 0.34, 0.06, wood)
        box(g, d * 0.51, 0.78, 0.67, 0.2, 0.24, 0.05, 'lamp')
        box(g, d * 0.68, 0.62, 0.63, 0.08, 1.2, 0.07, wood)
      }
      for (let i = 0; i < 6; i++) box(g, 0, 1.195 + 0.08 * i, 0, 1.32 - i * 0.2, 0.09, 1.21, white)
      box(g, 0, 0.37, 0.625, 0.48, 0.74, 0.07, k === 'barn' ? wood : blue, 0.04)
      dot(g, 0.15, 0.34, 0.68, 0.05, gold)
      box(g, 0.51, 1.59, -0.36, 0.23, 0.72, 0.26, wood)
      if (k === 'mill')
        for (let i = 0; i < 4; i++) {
          const r = group(g, 0, 1.48, 0.85)
          r.rotation.z = i * pi * 0.5 + 0.42
          box(r, 0, 0.47, 0, 0.16, 0.92, 0.07, white)
          box(r, 0, 0.72, 0.046, 0.19, 0.14, 0.04, red)
          dot(g, 0, 1.48, 0.92, 0.156, tan)
        }
      if (k === 'glass') for (let i = -2; i <= 2; i++) box(g, i * 0.27, 0.59, 0.694, 0.04, 1.16, 0.08, white)
    } else if (['oak', 'fir', 'hedge'].includes(k)) {
      cyl(g, 0, 0.56, 0, 0.13, 0.2, 1.08, bark, 8)
      if (k === 'fir')
        for (let i = 0; i < 3; i++)
          cyl(g, 0, 0.96 + i * 0.5, 0, 0.046, 0.9 - i * 0.155, 1.18, [0x227060, 0x36a06d, 0x82bc53][i], 9)
      else
        for (let j = 0; j < 6; j++)
          dot(
            g,
            0.42 * Math.sin(j * 2),
            k === 'hedge' ? 0.32 : 1.27 + j * 0.115,
            0.39 * Math.cos(j * 2),
            0.56,
            j % 2 ? 0x79b939 : 0x529938,
          )
    } else if (['sunflower', 'pink', 'rose', 'reed'].includes(k)) {
      for (let i = 0; i < 6; i++) {
        const x = 0.42 * Math.cos(i * 2.4),
          z = 0.46 * Math.sin(i * 2.4),
          y = 0.53 + (i % 3) * 0.14
        dot(g, x, 0.19, z, 0.3, i % 2 ? 0x68b14b : 0x32944a)
        cyl(g, x, y / 2, z, 0.026, 0.055, y, 0x528139, 6)
        if (k === 'reed') cyl(g, x, y + 0.21, z, 0.063, 0.087, 0.46, wood, 7)
        else {
          for (let j = 0; j < 5; j++)
            dot(
              g,
              x + 0.145 * Math.cos(j * 1.257),
              y,
              z + 0.145 * Math.sin(j * 1.257),
              0.154,
              { sunflower: gold, pink: 0xff94bc, rose: red }[k],
            )
          dot(g, x, y + 0.1, z, 0.12, k === 'sunflower' ? wood : gold)
        }
      }
    } else if (k === 'rock' || k === 'stone') {
      oval(g, 0, 0.45, 0, 0.86, 0.64, 0.71, k === 'rock' ? 0x7e888c : white, true)
      dot(g, 0.48, 0.24, 0.41, 0.28, k === 'rock' ? 0x94b84a : tan)
    } else if (['red', 'blue', 'yellow'].includes(k)) {
      cyl(g, 0, 0.22, 0, 0.89, 0.63, 0.4, bark).scale.z = 0.47
      cyl(g, 0, 1.19, 0, 0.042, 0.042, 1.94, wood)
      for (let i = 0; i < 10; i++)
        box(
          g,
          0.31 - i * 0.034,
          0.56 + i * 0.15,
          0,
          0.88 - 0.083 * i,
          0.16,
          0.11,
          i === 3 ? white : { red, blue, yellow: gold }[k],
        )
      dot(g, 0, 2.2, 0, 0.081, white)
    } else if (k === 'pond' || k === 'spring' || k === 'pool') {
      cyl(g, 0, 0.15, 0, 0.92, 0.82, 0.29, k === 'pool' ? wood : 0xbcb9a9)
      cyl(g, 0, 0.306, 0, 0.78, 0.79, 0.067, water)
      for (let i = 0; i < 4; i++)
        dot(g, 0.73 * Math.cos(i), 0.27, -0.7 * Math.sin(i), 0.2, i % 2 ? 0x7aac55 : 0xd1cdb4)
      if (k === 'spring')
        for (let i = 1; i < 4; i++) dot(g, 0, 0.29 + 0.28 * i, 0, 0.18 - i * 0.019, 0x98f4ff)
    } else if (['cross', 'bend', 'pipe'].includes(k)) {
      for (const d of { cross: [0, 1, 3], bend: [0, 1], pipe: [0, 2] }[k]) {
        const a = group(g, 0, 0, 0, (-d * pi) / 2)
        box(a, 0, 0.138, -0.49, 0.68, 0.18, 1.43, wet ? water : 0x917b5c)
        for (let s of [-1, 1]) box(a, s * 0.46, 0.18, -0.77, 0.19, 0.34, 0.86, tan)
      }
    } else if (k === 'field' || k === 'veg') {
      box(g, 0, 0.13, 0, 1.72, 0.19, 1.57, wet ? blue : bark, 0.08)
      for (let i = -1; i <= 1; i++)
        for (let j = -1; j <= 1; j++) {
          if (k === 'veg') dot(g, i * 0.51, 0.37, j * 0.45, 0.26, 0x8ce14a)
          else cyl(g, i * 0.51, 0.52, j * 0.45, 0.11, 0.16, 0.71, gold, 6)
        }
    } else if (k === 'trail' || k === 'gate') {
      for (let j = -3; j <= 3; j++)
        box(g, 0, 0.095, j * 0.33, 1.25, 0.18, 0.31, k === 'trail' ? 0xdad2b5 : tan, 0.04)
      if (k === 'gate')
        for (let i of [-1, 1]) {
          for (let j of [-1, 1]) cyl(g, i * 0.61, 0.39, j * 0.82, 0.072, 0.089, 0.76, wood)
          box(g, i * 0.61, 0.62, 0, 0.11, 0.11, 1.82, white)
        }
    } else if (k === 'post' || k === 'post2') {
      for (const i of [-1, 0, 1]) box(g, i * 0.62, 0.5, 0, 0.17, 1, 0.17, k === 'post' ? wood : white, 0.04)
      for (const i of [0.32, 0.71]) box(g, 0, i, 0.08, 1.74, 0.14, 0.12, k === 'post' ? tan : white)
    } else if (k === 'hive' || k === 'bread') {
      for (let j = 0; j < (k === 'hive' ? 5 : 1); j++) {
        const w = 0.71 - 0.025 * j * j
        oval(g, 0, 0.28 + j * 0.26, 0, w, 0.35, k === 'hive' ? w : 0.5, j % 2 ? tan : gold)
      }
      if (k === 'hive') dot(g, 0, 0.47, 0.58, 0.201, bark)
      else
        for (let i = -1; i <= 1; i++) oval(g, i * 0.31, 0.54, 0, 0.064, 0.056, 0.23, white).rotation.y = 0.3
    } else {
      const c = { crab: 0xf26038, owl: 0x876058, fox: 0xd66c2e, hog: 0x956044, gull: white, bee: gold }[k]
      oval(g, 0, 0.52, 0, 0.56, 0.52, 0.51, c)
      dot(g, 0, 0.44, 0.32, 0.36, k === 'bee' ? bark : white)
      if (k === 'hog')
        for (let i = 0; i < 8; i++) cyl(g, 0.4 * Math.cos(i), 1, 0.3 * Math.sin(i), 0.01, 0.12, 0.39, bark, 5)
      for (let i of [-1, 1]) {
        if (k === 'crab') dot(g, i * 0.61, 0.77, 0.11, 0.215, red)
        if (k === 'bee' || k === 'gull')
          oval(g, 0.59 * i, 0.76, 0, 0.39, 0.12, 0.27, white).rotation.z = 0.44 * i
        if (k === 'fox' || k === 'owl') cyl(g, 0.29 * i, 0.99, 0.04, 0.03, 0.23, 0.46, c, 6)
        oval(g, i * 0.22, 0.72, 0.396, 0.15, 0.17, 0.13, white)
        oval(g, i * 0.22, 0.73, 0.51, 0.071, 0.094, 0.06, dark)
        dot(g, i * 0.22, 0.13, 0.28, 0.119, gold)
      }
      dot(g, 0, 0.55, 0.65, 0.108, k === 'fox' ? dark : gold)
      if (k === 'fox') oval(g, 0.51, 0.56, -0.49, 0.29, 0.65, 0.33, tan).rotation.z = -0.53
    }
  }
  function model(k, wet = false) {
    const key = k + (wet ? '!' : '')
    if (!models.has(key)) {
      const g = new T.Group()
      make(g, k, wet)
      models.set(key, bake(g))
    }
    return models.get(key).clone()
  }
  function set(g, k, x, y, z, r = 1, a = 0) {
    const m = model(k)
    g.add(m)
    m.scale.setScalar(r)
    m.position.set(x, y, z)
    m.rotation.y = a
    return m
  }
  const themes = [
    ['tower', 'lily', 'fir'],
    ['barn', 'gate', 'cow'],
    ['mill', 'bread', 'oak'],
    ['glass', 'pink', 'rose'],
    ['pond', 'crab', 'rock'],
    ['cabin', 'fir', 'oak'],
    ['hive', 'sunflower', 'bee'],
    ['lamp', 'ship', 'lamp2'],
    ['spring', 'veg', 'field'],
    ['reed', 'pond', 'egret'],
    ['yellow', 'red', 'blue'],
    ['tower', 'bunny', 'egret'],
    ['reed', 'crab', 'pink'],
    ['spring', 'field', 'oak'],
    ['lamp2', 'owl', 'lamp'],
    ['mill', 'red', 'yellow'],
  ]
  const colors = [0xffdb8d, 0x85be5a, 0xbada59]
  function mound(g, scale, c) {
    for (const [i, y] of [-0.56, -0.22, -0.06].entries()) {
      const o = cyl(
        g,
        0,
        y,
        0,
        scale * [1, 0.92, 0.895][i],
        scale * [1.06, 0.96, 0.91][i],
        [0.49, 0.28, 0.12][i],
        i === 2 ? c : colors[i],
        28,
      )
      o.scale.z = 0.85
    }
  }
  const islets = themes.map(([a, b, c], i) => {
    const g = group(chart)
    mound(g, 1.87, [0xb4d554, 0x9ed567, 0x98cd4d][i % 3])
    for (let j = 0; j < 9; j++)
      dot(g, 1.36 * Math.cos(0.38 * j), 0.1, -1.05 * Math.sin(0.38 * j), 0.25, j % 2 ? 0x55a958 : 0x68af36)
    set(g, a, 0, 0.03, -0.24, 1.02, 0.24)
    set(g, b, -0.82, 0.04, 0.31, 0.64, 0.12)
    set(g, c, 0.75, 0.03, 0.3, 0.68, -0.31)
    return bake(g)
  })
  mound(board, 7.26, 0x9ece59)
  const ground = group(garden)
  for (let j = 0; j < 55; j++) {
    const a = 2.4 * j,
      x = 5.92 * Math.cos(a),
      z = 4.55 * Math.sin(a)
    if (Math.abs(x) < 4.7 && Math.abs(z) < 4) continue
    dot(ground, x, 0.09, z, 0.24 + (j % 4) * 0.072, j % 2 ? 0x77b844 : 0x4da54b)
    if (j % 3 !== 0) dot(ground, x, 0.38, z, 0.081, j % 2 ? white : gold)
  }
  for (let i = -2; i <= 2; i++) set(ground, 'lily', i * 2.16, 0.03, 4.12, 0.47)
  bake(ground)
  const pos = (i) => [((i % 4) - 1.5) * 2.34, 0.12, (Math.floor(i / 4) - 1) * 2.31 + 0.52]
  for (let i = 0; i < 12; i++) {
    const [x, , z] = pos(i)
    box(tiles, x, 0.031, z, 2.22, 0.153, 2.19, (i + Math.floor(i / 4)) % 2 ? 0xbddf70 : 0xcae479, 0.08)
  }
  for (let i = 0; i < 48; i++) {
    const a = i * 2.4
    const x = 5.72 * Math.sin(a),
      z = 4.67 * Math.cos(a)
    if ((Math.abs(x) < 4.8 && z > 0) || (Math.abs(x) < 2.4 && z < 0)) continue
    dot(board, x, 0.06, z, 0.26 + (i % 4) * 0.074, [0x84bd39, 0x51ac55, 0x2e915f][i % 3])
    if (i % 3 === 1) dot(board, x, 0.48, z, 0.111, i % 2 ? white : gold)
  }
  for (let i of [-1, 1]) {
    set(board, 'fir', 5.01 * i, 0, -2.34, 0.82)
    set(board, 'oak', 5.52 * i, 0, -0.55, 0.71)
    set(board, 'lily', 5.14 * i, 0, 1.35, 0.66)
    for (let j = 0; j < 8; j++) box(board, 1.5 * i, -0.18, 4.5 + j * 0.23, 1.1, 0.15, 0.206, tan)
  }
  bake(board)
  const lawn = bake(tiles)
  const moveables = group(garden)
  const flags = islets.map((o, i) => {
    const g = group(o, 1.14, 0, -0.67)
    cyl(g, 0, 1.03, 0, 0.045, 0.055, 2.13, wood)
    box(g, 0.32, 1.82, 0, 0.59, 0.39, 0.065, [red, blue, gold][i % 3], 0.028)
    dot(g, 0, 2.14, 0, 0.091, gold)
    return bake(g)
  })
  const vivid = islets[0].children[0].material,
    distant = vivid.clone()
  distant.color.setRGB(0.38, 0.61, 0.82)
  // One draw for the dotted sailing route. Its points follow the map on resize.
  const dots = new T.InstancedMesh(
    new T.CircleGeometry(0.075, 8),
    new T.MeshBasicMaterial({ color: 0xfff8db }),
    (islets.length - 1) * 12,
  )
  dots.frustumCulled = false
  chart.add(dots)
  const dotPose = new T.Matrix4().makeRotationX(-pi / 2)
  const pins = (i) => pos(i)
  function update(state) {
    chart.visible = state.map
    garden.visible = !state.map
    if (state.map) {
      flags.forEach((flag, i) => {
        flag.visible = i < state.done
        islets[i].children[0].material = i <= state.opened ? vivid : distant
      })
      return
    }
    lawn.visible = !state.shot
    props.clear()
    moveables.clear()
    const [a, b, c] = themes[state.index]
    set(props, a, 0, 0.03, -4, 1.32)
    set(props, b, -1.97, 0.03, -4, 0.88, 0.34)
    set(props, c, 1.97, 0.03, -4, 0.89, -0.4)
    for (const [k, i] of Object.entries(state.layout)) {
      const m = model(k, !!state.wet?.includes(k))
      moveables.add(m)
      m.position.set(...pos(i))
      if (state.shot) m.position.y = 0.01
      if (state.turns[k]) m.rotation.y = (-pi / 2) * state.turns[k]
      if (k === 'tower' || k === 'lamp' || k === 'lamp2') m.scale.setScalar(0.78)
    }
  }
  function frame(v, w, h) {
    const points = {}
    if (v.map) {
      const n = 4,
        top = mapTop(h),
        availableH = Math.max(150, h - top - (h < 540 ? 62 : 110))
      const scale = Math.min((w - 12) / (n * 4.78), availableH / (n * 4.69))
      const dx = Math.min(7.8, (w - 12) / (n * scale)),
        dz = Math.min(9.8, availableH / (n * scale * Math.sin(0.92)))
      dots.count = 0
      islets.forEach((o, i) => {
        const row = Math.floor(i / n),
          col = row % 2 ? n - 1 - (i % n) : i % n
        o.position.set((col - (n - 1) * 0.5) * dx, 0, (row - (islets.length / n - 1) * 0.5) * dz)
        points[i] = [o.position.x, 0, o.position.z + 1.96]
        if (!i) return
        const start = islets[i - 1].position
        const delta = o.position.clone().sub(start)
        const distance = delta.length()
        const steps = Math.max(2, Math.round((distance - 4) / 0.52))
        for (let j = 0; j < steps; j++) {
          const t = (2 + ((distance - 4) * (j + 0.5)) / steps) / distance
          dots.setMatrixAt(
            dots.count++,
            dotPose.setPosition(start.x + t * delta.x, -0.42, start.z + t * delta.z),
          )
        }
      })
      dots.instanceMatrix.needsUpdate = true
      return { points, scale, dx, dz, x: w / 2, y: top + availableH / 2 - 4, a: 0, t: 0.92 }
    }
    for (let i = 0; i < 12; i++) points[i] = pins(i)
    if (v.shot)
      return { points, scale: Math.min(w / 16.4, h / 14.25), x: w / 2, y: h / 2, a: v.angle * 0.37, t: 0.79 }
    const side = w >= 850 || (h < 560 && w > h * 1.42)
    const rail = side ? (w >= 850 ? 305 : 240) : 0
    const scale = Math.min((w - rail) / (v.angle ? 14.5 : 12.95), (h - (side ? 130 : 290)) / 10.6)
    return {
      points,
      scale: Math.max(8, scale),
      x: (w + rail) / 2,
      y: h / 2 + (side ? -4 : 29),
      a: v.angle * 0.37,
      t: 0.885,
    }
  }
  return { shore, update, frame }
}
