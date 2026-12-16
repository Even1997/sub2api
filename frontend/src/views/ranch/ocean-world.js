import { createIsles } from './miniatures.js'
import * as T from 'three'
import { RoundedBoxGeometry } from 'three/examples/jsm/geometries/RoundedBoxGeometry.js'
import { mergeGeometries } from 'three/examples/jsm/utils/BufferGeometryUtils.js'
export function world(canvas, signal) {
  const renderer = new T.WebGLRenderer({
    canvas,
    antialias: true,
    alpha: false,
    powerPreference: 'low-power',
    preserveDrawingBuffer: true,
  })
  renderer.setPixelRatio(1)
  renderer.shadowMap.enabled = true
  renderer.shadowMap.type = T.PCFShadowMap
  renderer.shadowMap.autoUpdate = false
  const scene = new T.Scene(),
    cam = new T.OrthographicCamera(-10, 10, 8, -8, 0.1, 100)
  let seed = 825,
    rand = () => (seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296
  const pi = Math.PI,
    tau = pi * 2,
    cos = Math.cos,
    sin = Math.sin,
    V = (x, y, z) => new T.Vector3(x, y, z)
  function at(parent, obj, x = 0, y = 0, z = 0, ry = 0) {
    obj.position.set(x, y, z)
    obj.rotation.y = ry
    parent.add(obj)
    return obj
  }
  function group(parent, ...pos) {
    return at(parent, new T.Group(), ...pos)
  }
  const base = group(scene),
    sun = at(scene, new T.DirectionalLight(0xffe2ad, 2.18), -10, 15, 6)
  const sky = at(scene, new T.HemisphereLight(0xfffaff, 0xffcd9a, 1.65), 0, 10, 0)
  sun.castShadow = true
  sun.shadow.mapSize.set(1536, 1536)
  sun.shadow.bias = -0.00045
  sun.shadow.normalBias = 0.025
  sun.shadow.radius = 2.5
  Object.assign(sun.shadow.camera, { left: -11, right: 11, top: 11, bottom: -11, near: 1, far: 43 })
  const solid = new T.MeshLambertMaterial({ vertexColors: true, side: T.DoubleSide }),
    lightMat = new T.MeshBasicMaterial({ color: 0xffda72, side: T.DoubleSide })
  const g0 = new T.BoxGeometry(1, 1, 1),
    circle = new T.SphereGeometry(1, 10, 7),
    stone = new T.DodecahedronGeometry(1, 0)
  const wood = 0x99542b,
    tan = 0xe6ad60,
    bark = 0x78442f,
    white = 0xfff1cc,
    blue = 0x217b84,
    dark = 0x244341,
    red = 0xe65b37,
    deep = 0x953432,
    gold = 0xffbf37,
    leaf = 0x77b53d
  function obj(p, geo, x, y, z, c, w = 1, h = 1, d = 1) {
    const o = at(p, new T.Mesh(geo, c === 'lamp' ? lightMat : solid), x, y, z)
    o.scale.set(w, h, d)
    o.userData.pig = c
    return o
  }
  function box(p, x, y, z, w, h, d, c, r = 0) {
    return r ? obj(p, new RoundedBoxGeometry(w, h, d, 1, r), x, y, z, c) : obj(p, g0, x, y, z, c, w, h, d)
  }
  function oval(p, x, y, z, w, h, d, c, s = false) {
    return obj(p, s ? stone : circle, x, y, z, c, w, h, d)
  }
  function cyl(p, x, y, z, rt, rb, h, c, n = 12) {
    return obj(p, new T.CylinderGeometry(rt, rb, h, n), x, y, z, c)
  }
  function beam(p, a, b, r, c, n = 6) {
    const v = V(...b).sub(V(...a)),
      mid = V(...a).addScaledVector(v, 0.5)
    const o = cyl(p, mid.x, mid.y, mid.z, r, r, v.length(), c, n)
    o.quaternion.setFromUnitVectors(V(0, 1, 0), v.normalize())
    return o
  }
  function bake(root) {
    root.updateWorldMatrix(true, true)
    const inv = root.matrixWorld.clone().invert(),
      parts = [[], []]
    root.traverse((o) => {
      if (!o.isMesh) return
      const geom = o.geometry.index ? o.geometry.toNonIndexed() : o.geometry.clone()
      geom.applyMatrix4(new T.Matrix4().multiplyMatrices(inv, o.matrixWorld))
      geom.deleteAttribute('uv')
      const lit = o.material === lightMat
      if (!lit && !geom.attributes.color) {
        const c = new T.Color(o.userData.pig)
        const arr = new Float32Array(geom.attributes.position.count * 3)
        for (let j = 0; j < arr.length; j += 3) c.toArray(arr, j)
        geom.setAttribute('color', new T.BufferAttribute(arr, 3))
      }
      parts[lit ? 1 : 0].push(geom)
    })
    root.clear()
    parts.forEach((a, i) => {
      if (a.length) {
        const mesh = new T.Mesh(mergeGeometries(a), i ? lightMat : solid)
        mesh.castShadow = !i
        mesh.receiveShadow = !i
        root.add(mesh)
      }
    })
    return root
  }
  const edge = (a) => 1 + 0.048 * sin(5 * a + 1) + 0.042 * sin(3 * a) + 0.022 * cos(8 * a)
  const coast = (a, r) => [cos(a) * r * edge(a), sin(a) * r * edge(a) * 0.84]
  function island(rings) {
    let pos = [],
      colors = [],
      n = 96
    for (let i = 0; i < n; i++) {
      const add = (j, k) => {
        let [r, h, tint] = rings[k],
          [x, z] = coast((j * tau) / n, r)
        pos.push(x, h, z)
        colors.push(...new T.Color(tint).multiplyScalar(0.96 + 0.04 * sin(j * 0.62)).toArray())
      }
      for (let k = 1; k < rings.length; k++) {
        add(i, k - 1)
        add(i + 1, k - 1)
        add(i + 1, k)
        add(i, k - 1)
        add(i + 1, k)
        add(i, k)
      }
    }
    const geo = new T.BufferGeometry()
    geo.setAttribute('position', new T.Float32BufferAttribute(pos, 3))
    geo.setAttribute('color', new T.Float32BufferAttribute(colors, 3))
    geo.computeVertexNormals()
    obj(base, geo, 0, 0, 0, leaf)
  }
  island([
    [0, 0, 0xa8ce56],
    [5.8, 0, 0xa8d756],
    [6.7, -0.04, 0x94c54c],
    [6.85, -0.16, 0x76af42],
    [6.91, -0.42, 0xa78a51],
    [7.18, -0.44, 0xffdc8e],
    [7.84, -0.64, 0xffe6a8],
    [8.3, -1.08, 0xffe3a0],
  ])
  const seaMat = new T.ShaderMaterial({
    uniforms: {
      span: { value: new T.Vector2() },
      arch: { value: 0 },
      clock: { value: 0 },
      night: { value: 0 },
      dusk: { value: 0 },
    },
    vertexShader: `
varying vec3 p;
void main(){p=(modelMatrix*vec4(position,1.)).xyz;gl_Position=projectionMatrix*viewMatrix*vec4(p,1.);}`,
    fragmentShader: `
varying vec3 p;uniform float clock,night,dusk,arch;uniform vec2 span;
float hash(vec2 p){return fract(sin(dot(p,vec2(127.1,311.7)))*43758.5453);}
float noise(vec2 p){vec2 a=floor(p),u=fract(p); u=u*u*(3.-2.*u);return mix(mix(hash(a),hash(a+vec2(1,0)),u.x),mix(hash(a+vec2(0,1)),hash(a+1.),u.x),u.y);}
void main(){
vec2 uv=p.xz;float t=clock*.6;vec2 q=uv/vec2(1.,.84);float a=atan(q.y,q.x);
float r=length(q)/(1.+.048*sin(5.*a+1.)+.042*sin(3.*a)+.022*cos(8.*a))-7.92;
if(arch>0.){
 vec2 edge=(vec2(arch,16./arch)-1.)*.5;
 vec2 off=uv-span*clamp(floor(uv/span+edge+.5)-edge,-edge,edge);
 r=length(off/vec2(1.,.85))-1.87;
} else if(arch<0.)r=length(uv/vec2(1.,.85))-7.35;
float wave=noise(uv*1.3+t*.13)*.23+.05*sin(uv.y*6.+t);
float d=r+wave;
vec3 sea=mix(vec3(.18,.78,.78),vec3(.05,.51,.71),smoothstep(0.,7.,d+noise(uv*.5)*1.7));
sea=mix(vec3(.64,.95,.83),sea,smoothstep(0.,1.5,d));
sea+=.045*noise(uv*1.4-t*.1);
sea=mix(sea,vec3(1.,.64,.44),dusk*.38);
sea=mix(sea,sea*vec3(.19,.34,.63),night);
float foam=1.-smoothstep(.18,.31,d+.08*sin(a*34.+t));
float lace=sin(d*11.-2.*sin(t)+.1)*.5+.5;
float ripple=noise(uv*vec2(1.4,10.)+vec2(t*.4,t*.85));
float glint=smoothstep(.86,.987,ripple);
float light=smoothstep(.78,.96,lace)*smoothstep(.24,.8,ripple)*(1.-smoothstep(.3,1.6,d));
gl_FragColor=vec4(mix(sea,vec3(.97,1.,.95),max(foam,max(glint*.38,light*.89))*(1.-night*.6)),1.);
}`,
  })
  const sea = at(scene, new T.Mesh(new T.PlaneGeometry(150, 150), seaMat), 0, -0.71, 0)
  sea.rotation.x = -pi / 2
  // Terrain hides most of the sea. Let depth testing skip covered water fragments.
  sea.renderOrder = 1
  const shadeCanvas = document.createElement('canvas')
  shadeCanvas.width = shadeCanvas.height = 64
  const cx = shadeCanvas.getContext('2d'),
    gr = cx.createRadialGradient(32, 32, 0, 32, 32, 32)
  gr.addColorStop(0, '#3c2411a0')
  gr.addColorStop(0.5, '#4329155c')
  gr.addColorStop(1, '#381f0f00')
  cx.fillStyle = gr
  cx.fillRect(0, 0, 64, 64)
  const blobs = []
  function shade(x, z, w, d, y = 0.013) {
    blobs.push([x, z, w, d, y])
  }
  function blobLayer() {
    const o = new T.InstancedMesh(
      new T.PlaneGeometry(2, 2),
      new T.MeshBasicMaterial({
        map: new T.CanvasTexture(shadeCanvas),
        transparent: true,
        depthWrite: false,
      }),
      blobs.length,
    )
    const e = new T.Object3D()
    blobs.forEach(([x, z, w, d, y], i) => {
      e.position.set(x, y, z)
      e.rotation.x = -pi / 2
      e.scale.set(w, d, 1)
      e.updateMatrix()
      o.setMatrixAt(i, e.matrix)
    })
    scene.add(o)
  }
  function fence(ax, az, bx, bz, steps, c = white) {
    for (let i = 0; i <= steps; i++) {
      let x = ax + ((bx - ax) * i) / steps,
        z = az + ((bz - az) * i) / steps
      box(base, x, 0.25, z, 0.13, 0.56, 0.13, c, 0.025)
      shade(x, z, 0.2, 0.2)
    }
    for (let y of [0.19, 0.38]) beam(base, [ax, y, az], [bx, y, bz], 0.052, c, 5)
  }
  function tree(x, z, r, style = 0) {
    const a = group(base, x, -0.04, z, rand() * pi),
      cl = [0x57a345, 0x81bd3c, 0x49985c, 0x9ec742, 0x429144][style]
    a.scale.setScalar(r)
    shade(x, z, 1.15 * r, 0.91 * r)
    cyl(a, 0, 0.55, 0, 0.108, 0.19, 1.23, bark, 7)
    if (style === 2 || style === 4) {
      for (let i = 0; i < 3; i++) {
        let c = [0x217c67, 0x349361, 0x67ae55][i]
        cyl(a, 0, 1.06 + i * 0.53, 0, 0.12, 0.8 - i * 0.14, 1.15, c, 9)
      }
    } else {
      oval(a, 0, 1.46, 0, 0.94, 0.98, 0.9, cl, true)
      for (let i = 0; i < 7; i++) {
        let b = (tau * i) / 7
        oval(a, 0.55 * cos(b), 1.23 + 0.31 * rand(), 0.56 * sin(b), 0.5 + rand() * 0.19, 0.63, 0.52, cl, true)
        if (i % 2 === 0 && style === 1)
          oval(a, 1.03 * cos(b), 1.37, 1.04 * sin(b), 0.117, 0.13, 0.117, 0xfa6938)
      }
      oval(a, -0.18, 2, 0.05, 0.73, 0.64, 0.66, cl, true)
    }
  }
  function flower(x, z, r, c = white) {
    cyl(base, x, r * 0.54, z, 0.013, 0.015, r, 0x53823c, 4)
    for (let i = 0; i < 5; i++)
      oval(base, x + 0.055 * cos(i * 1.256), r, z + 0.055 * sin(i * 1.256), 0.045, 0.036, 0.049, c, true)
    oval(base, x, r + 0.031, z, 0.049, 0.048, 0.05, gold, true)
  }
  for (let [x, z, w, k] of [
    [-5, -2, 1.15, 2],
    [-4.4, -3, 0.89, 1],
    [-3.7, -3.9, 1, 0],
    [-0.9, -4.3, 1.15, 4],
    [0.1, -4.8, 0.9, 2],
    [1, -3.6, 0.82, 1],
    [4.32, -2.95, 1.1, 4],
    [5.25, -1.78, 1.06, 1],
    [5.71, -0.8, 0.76, 0],
    [-5.34, 0.4, 0.85, 1],
    [-5.8, -0.6, 0.8, 0],
    [-4.6, 2.9, 0.66, 0],
    [-3.95, 3.68, 0.6, 1],
    [4.85, 2, 0.79, 3],
    [5.15, 1, 0.7, 4],
  ])
    tree(x, z, w, k)
  for (let i = 0; i < 145; i++) {
    const a = rand() * tau,
      r = 6.36 + rand() * 0.45,
      [x, z] = coast(a, r)
    if (z > 1 && Math.abs(x - 1) < 1.6) continue
    const s = 0.1 + rand() * 0.38
    if (i % 2 === 0) {
      oval(
        base,
        x,
        0.08,
        z,
        s,
        s * (0.8 + rand() * 0.4),
        s * 0.9,
        [0x49954a, 0x98c745, 0x539e37, 0x329374][i % 5],
        true,
      )
      shade(x, z, s * 1.65, s * 1.33)
    } else flower(x, z, 0.13 + rand() * 0.19, [white, 0xffab20, 0xff7863][i % 3])
  }
  for (let i = 0; i < 72; i++) {
    const a = rand() * tau,
      [x, z] = coast(a, 6.93 + rand() * 2.91)
    if (z > 2 && x > -1 && x < 4) continue
    const s = 0.06 + rand() ** 3 * 0.65
    oval(base, x, -0.67, z, s, 0.7 * s, 0.81 * s, [0x8f8780, 0xaab1aa, 0xc1b7a5][i % 3], true).rotation.y = a
  }
  function path(x1, z1, x2, z2) {
    const n = Math.ceil(Math.hypot(x1 - x2, z1 - z2) * 4)
    for (let i = 0; i <= n; i++) {
      let x = x1 + ((x2 - x1) * i) / n,
        z = z1 + ((z2 - z1) * i) / n
      oval(base, x, 0.003, z, 0.63 + rand() * 0.1, 0.01 + rand() * 0.005, 0.66, 0xe7c279, true)
      if (i % 2 === 0)
        oval(base, x + rand() * 0.27 - 0.13, 0.018, z, 0.18 + rand() * 0.09, 0.018, 0.13, 0xf4da9a, true)
    }
  }
  path(-2, -1, 0, 0)
  path(0, 0, 0.45, 2)
  path(0.45, 2, 1, 4.95)
  path(0, 0, 2.58, -1.39)
  path(0.32, 1, -1.62, 1.61)
  path(0.53, 2.48, 3, 2.15)
  function cottage(parent, x, z, rot, s, c) {
    const p = group(parent, x, 0, z, rot)
    p.scale.setScalar(s)
    shade(x, z, 2 * s, 1.55 * s)
    box(p, 0, 0.86, 0, 2.36, 1.7, 1.84, white, 0.055)
    box(p, 0, 0.15, 0, 2.5, 0.28, 1.95, 0xb28967, 0.05)
    for (let i of [-1, 1]) {
      box(p, i * 1.13, 0.86, 0, 0.13, 1.6, 1.96, wood)
      box(p, 0, 0.92, i * 0.95, 0.83, 1.45, 0.1, wood, 0.04)
      box(p, 0, 0.8, i * 1.014, 0.64, 1.26, 0.08, blue, 0.04)
      oval(p, 0.2, 0.77, i * 1.06, 0.05, 0.05, 0.05, gold)
      for (let j of [-1, 1]) {
        box(p, j * 0.74, 1, i * 0.95, 0.49, 0.64, 0.1, tan)
        box(p, j * 0.74, 1, i * 1.01, 0.37, 0.5, 0.04, 'lamp')
        box(p, j * 0.74, 1, i * 1.05, 0.045, 0.5, 0.04, white)
        box(p, j * 0.74, 1, i * 1.05, 0.4, 0.045, 0.045, white)
      }
      box(p, i * 1.2, 1, 0, 0.09, 0.71, 0.8, blue)
      box(p, i * 1.25, 1, 0, 0.04, 0.55, 0.65, 'lamp')
      box(p, i * 1.27, 1, 0, 0.05, 0.6, 0.06, white)
      box(p, i * 1.27, 1, 0, 0.05, 0.06, 0.68, white)
    }
    for (let i = 0; i < 13; i++) box(p, 0, 1.68 + i * 0.075, 0, 2.4 - i * 0.18, 0.085, 1.84, white)
    for (let side of [-1, 1]) {
      const r = group(p, 0, 2.76, 0)
      r.rotation.z = -side * 0.674
      box(r, 0.94 * side, 0, 0, 1.9, 0.17, 2.4, deep, 0.04)
      for (let j = 0; j < 5; j++)
        for (let k = 0; k < 7; k++) {
          box(
            r,
            side * (0.21 + j * 0.38),
            0.114,
            -1.06 + 0.353 * k,
            0.425,
            0.145,
            0.36,
            [c, c, c, 0xed713c][Math.floor(rand() * 4)],
            0.045,
          ).rotation.z = -side * 0.07
        }
      box(r, 0.96 * side, 0, 1.235, 1.97, 0.16, 0.14, white, 0.03)
    }
    box(p, 0.77, 2.5, -0.4, 0.4, 1.26, 0.38, 0xb25839, 0.02)
    box(p, 0.77, 3.15, -0.4, 0.51, 0.15, 0.5, deep, 0.03)
    return p
  }
  cottage(base, -2.53, -2.45, 0.29, 1.12, red)
  const mill = group(base, 2.56, 0, -2.65, -0.26)
  shade(2.56, -2.65, 1.75, 1.45)
  cyl(mill, 0, 1.48, 0, 0.78, 1.18, 2.96, white, 20)
  for (let y of [0.22, 1.9, 2.86])
    cyl(mill, 0, y, 0, 1.24 - y * 0.134, 1.24 - y * 0.134, 0.13, y > 1 ? wood : 0xb59576, 20)
  cyl(mill, 0, 3.54, 0, 0.065, 1.05, 1.26, blue, 20)
  oval(mill, 0, 4.2, 0, 0.12, 0.15, 0.12, gold)
  box(mill, 0, 0.56, 1.13, 0.57, 1.11, 0.11, 0xbf5932, 0.05)
  for (let i = 0; i < 7; i++) {
    const a = 0.88 + i * 0.74
    const w = group(mill, 0.99 * sin(a), 1.32, 0.99 * cos(a), a)
    box(w, 0, 0, 0, 0.42, 0.62, 0.12, wood)
    box(w, 0, 0, 0.06, 0.31, 0.53, 0.09, 'lamp')
    box(w, 0, 0, 0.11, 0.034, 0.53, 0.045, white)
  }
  const sails = group(scene, 2.56 - 1.15 * sin(0.26), 2.69, -2.65 + 1.15 * cos(0.26), -0.26)
  sails.rotation.order = 'YXZ'
  for (let i = 0; i < 4; i++) {
    let b = group(sails)
    b.rotation.z = (i * pi) / 2
    box(b, 0, 1, 0, 0.085, 2.08, 0.11, wood)
    box(b, 0.18, 1.3, 0.007, 0.34, 1.4, 0.047, white)
    for (let j = 0; j < 6; j++) box(b, 0.19, 0.6 + j * 0.28, 0.041, 0.41, 0.031, 0.026, tan)
    box(b, 0.36, 1.29, 0.046, 0.044, 1.45, 0.045, wood)
    box(b, 0.18, 1.82, 0.045, 0.33, 0.1, 0.026, red)
  }
  oval(sails, 0, 0, 0.09, 0.2, 0.2, 0.15, tan)
  oval(sails, 0, 0, 0.21, 0.11, 0.11, 0.1, red)
  bake(sails)
  fence(-4.55, -1.43, -4.6, 1.04, 3)
  fence(-4.6, 1.04, -1.72, 1.04, 4)
  fence(-1.72, 1.04, -1.65, 0.5, 1)
  fence(1.86, 0.7, 4.34, 0.67, 4)
  fence(4.34, 0.67, 4.36, 2.94, 3)
  fence(4.36, 2.94, 2.17, 3.32, 3)
  for (let i = 0; i < 135; i++) {
    let x = rand() * 11 - 5.5,
      z = rand() * 8.4 - 4.2
    if (
      Math.hypot(x, z / 0.84) > 5.86 ||
      Math.abs(x - 0.2) < 0.74 ||
      (z > 1 && x < -1) ||
      (x > 1.6 && x < 4.1 && z > 0.68 && z < 3.2)
    )
      continue
    if (i % 3 === 0) {
      flower(x, z, rand() * 0.26 + 0.12, i % 2 ? white : 0xff9161)
      continue
    }
    for (let k = -1; k <= 1; k++)
      cyl(base, x + k * 0.057, 0.08, z, 0, 0.05, 0.16 + rand() * 0.16, 0x78ad2d, 4).rotation.z = -k * 0.45
  }
  const wheat = group(scene, -2.27, 0, 2.63, -0.25),
    sprout = group(scene, -2.27, 0, 2.63, -0.25),
    field = group(base, -2.27, 0, 2.63, -0.25)
  for (let j = 0; j < 4; j++) {
    let z = (j - 1.5) * 0.45
    box(field, 0, 0.098, z, 3.15, 0.18, 0.42, 0xa76736, 0.08)
    for (let k = 0; k < 14; k++) {
      const x = (k - 6.5) * 0.212,
        y = 0.44 + rand() * 0.31
      cyl(wheat, x, y / 2 + 0.15, z, 0.024, 0.032, y, 0xe1a32b, 4)
      for (let e of [-1, 1]) {
        let o = oval(wheat, x + e * 0.046, y * 0.83, z, 0.052, 0.22, 0.045, 0xffbf24, true)
        o.rotation.z = e * -0.55
        let f = oval(sprout, x + 0.044 * e, 0.27, z, 0.042, 0.143, 0.07, 0x94c83b, true)
        f.rotation.z = e * -0.68
      }
      let wd = oval(wheat, x, y + 0.144, z, 0.096, 0.253, 0.105, k % 3 === 0 ? 0xffdc49 : 0xffb11c, true)
      wd.rotation.z = 0.35 * rand() - 0.23
    }
  }
  bake(wheat)
  bake(sprout)
  const eggs = group(scene, -3.72, 0, 0.22)
  oval(base, -3.72, 0.12, 0.22, 0.5, 0.16, 0.37, tan)
  for (let i = 0; i < 3; i++)
    oval(eggs, 0.22 * cos((i * tau) / 3), 0.29, 0.16 * sin((i * tau) / 3), 0.143, 0.19, 0.15, white)
  bake(eggs)
  function hen(x, z, rot, s = 1) {
    const p = group(scene, x, 0.01, z, rot)
    p.scale.setScalar(s)
    shade(x, z, 0.41 * s, 0.34 * s)
    oval(p, 0, 0.37, 0, 0.279, 0.285, 0.36, 0xfffbdd)
    oval(p, 0, 0.62, 0.185, 0.24, 0.25, 0.24, 0xfffbec)
    oval(p, 0, 0.72, 0.41, 0.045, 0.05, 0.044, white)
    oval(p, 0, 0.59, 0.423, 0.09, 0.05, 0.103, 0xff9425)
    oval(p, 0, 0.514, 0.387, 0.055, 0.082, 0.05, 0xe53821)
    for (let i = -1; i <= 1; i++)
      oval(p, 0, 0.88 - Math.abs(i) * 0.03, 0.18 + i * 0.082, 0.052, 0.09, 0.07, 0xef3c21)
    for (let d of [-1, 1]) {
      oval(p, d * 0.13, 0.659, 0.386, 0.032, 0.04, 0.033, 0x312723)
      oval(p, d * 0.26, 0.38, -0.04, 0.075, 0.16, 0.21, 0xffe7b3)
      oval(p, d * 0.08, 0.045, 0.05, 0.054, 0.042, 0.112, 0xff8f12)
    }
    oval(p, 0, 0.43, -0.32, 0.12, 0.2, 0.14, white).rotation.x = -0.49
    return bake(p)
  }
  const hens = [hen(-2.49, 0.32, 0.61), hen(-3.43, -0.52, 1.65, 0.84), hen(-1.8, -0.4, -0.5, 0.67)]
  const dairy = group(scene),
    cow = group(dairy, 3.2, 0.01, 1.98, -0.48)
  oval(cow, 0, 0.69, 0, 0.437, 0.483, 0.697, white)
  oval(cow, 0, 0.86, 0.49, 0.475, 0.448, 0.397, white)
  oval(cow, 0, 0.72, 0.84, 0.372, 0.2, 0.145, 0xffb495)
  oval(cow, -0.24, 1.05, 0.69, 0.208, 0.208, 0.13, dark)
  for (let side of [-1, 1]) {
    oval(cow, 0.21 * side, 0.955, 0.831, 0.046, 0.056, 0.039, 0x201720)
    oval(cow, 0.124 * side, 0.75, 0.98, 0.047, 0.035, 0.025, bark)
    oval(cow, 0.46 * side, 1.14, 0.45, 0.19, 0.089, 0.1, dark)
    cyl(cow, 0.26 * side, 1.27, 0.52, 0.02, 0.084, 0.21, tan)
    oval(cow, 0.39 * side, 0.76, -0.16, 0.088, 0.248, 0.31, dark)
    for (let d of [-1, 1]) {
      cyl(cow, 0.23 * side, 0.27, d * 0.365, 0.125, 0.104, 0.45, white)
      cyl(cow, 0.23 * side, 0.078, d * 0.365, 0.118, 0.118, 0.148, dark)
    }
  }
  bake(cow)
  cottage(dairy, 3.7, 0.8, -0.35, 0.54, red)
  for (let h of [...dairy.children]) if (h !== cow) bake(h)
  const milk = group(scene, 2.31, 0, 2.54)
  cyl(milk, 0, 0.26, 0, 0.135, 0.156, 0.42, white)
  cyl(milk, 0, 0.52, 0, 0.095, 0.144, 0.13, white)
  cyl(milk, 0, 0.604, 0, 0.097, 0.1, 0.056, red)
  bake(milk)
  const bot = group(scene, 0.25, 0.1, 1.12, -0.33)
  box(bot, 0, 0.43, 0, 0.6, 0.54, 0.44, blue, 0.1)
  box(bot, 0, 0.78, 0, 0.76, 0.57, 0.55, white, 0.15)
  box(bot, 0, 0.79, 0.2, 0.61, 0.4, 0.21, dark, 0.1)
  for (let d of [-1, 1]) {
    oval(bot, d * 0.119, 0.8, 0.31, 0.035, 0.066, 0.022, 'lamp')
    oval(bot, d * 0.42, 0.45, 0, 0.11, 0.19, 0.126, blue)
    cyl(bot, d * 0.266, 0.15, 0, 0.14, 0.14, 0.12, dark).rotation.z = pi / 2
    oval(bot, d * 0.094, 1.167, 0, 0.13, 0.05, 0.074, leaf).rotation.z = d * 0.39
  }
  bake(bot)
  for (let i = 0; i < 14; i++)
    box(base, 1, -0.095, 4.52 + 0.237 * i, 1.4, 0.145, 0.226, i % 2 ? 0xc88947 : 0xd69652, 0.021)
  for (let j = 0; j < 4; j++)
    for (let d of [-1, 1]) {
      cyl(base, 1 + d * 0.66, -0.261, 4.75 + j * 0.92, 0.088, 0.096, 0.98, wood, 9)
      cyl(base, 1 + d * 0.66, 0.119, 4.75 + j * 0.92, 0.096, 0.092, 0.09, white)
    }
  for (let k = 0; k < 3; k++) {
    const x = k === 0 ? 0.6 : 0.91,
      z = k === 0 ? 5.27 : 5.35,
      y = k === 2 ? 0.42 : 0.13
    box(base, x, y, z, 0.31, 0.3, 0.29, tan, 0.034)
    box(base, x, y, z, 0.051, 0.303, 0.3, wood)
  }
  const boat = group(scene, 2.98, -0.55, 6.58, -0.68)
  for (let [y, r, c] of [
    [0, 0.99, blue],
    [0.18, 1.08, red],
    [0.27, 1.13, white],
    [0.31, 1.03, tan],
  ])
    cyl(boat, 0, y, 0, r, r * 0.88, 0.16, c, 14).scale.z = 0.464
  box(boat, -0.33, 0.61, 0, 0.81, 0.49, 0.74, white, 0.074)
  box(boat, -0.33, 0.94, 0, 0.9, 0.31, 0.77, blue, 0.045)
  box(boat, -0.33, 1.147, 0, 1.01, 0.134, 0.87, red, 0.04)
  for (let d of [-1, 1]) box(boat, -0.33, 0.94, d * 0.388, 0.069, 0.31, 0.03, white)
  cyl(boat, -0.5, 1.342, 0, 0.108, 0.115, 0.32, dark)
  for (let d of [-1, 1]) {
    obj(boat, new T.TorusGeometry(0.143, 0.042, 6, 16), -0.33, 0.54, 0.484 * d, red)
    box(boat, 0.48, 0.46, 0.18 * d, 0.4, 0.21, 0.373, tan)
  }
  bake(boat)
  for (let i = 0; i < 20; i++) {
    const a = rand() * tau,
      [x, z] = coast(a, 9.8 + rand() * 11),
      s = 0.35 + rand() * 0.85
    if (z > 3.5 || Math.abs(x) < 5) continue
    oval(base, x, -0.85, z, s, s * 0.59, s * 0.8, 0x78918c, true)
    if (i % 3 === 0) oval(base, x, -0.6, z, s * 0.69, s * 0.53, s * 0.53, 0x7fbc70, true)
  }
  const lightsCanvas = document.createElement('canvas')
  lightsCanvas.width = lightsCanvas.height = 64
  const context = lightsCanvas.getContext('2d'),
    grad = context.createRadialGradient(32, 32, 0, 32, 32, 32)
  grad.addColorStop(0, '#ffecd999')
  grad.addColorStop(0.3, '#ffb76d55')
  grad.addColorStop(1, '#ffbb6800')
  context.fillStyle = grad
  context.fillRect(0, 0, 64, 64)
  const glow = new T.SpriteMaterial({
    map: new T.CanvasTexture(lightsCanvas),
    transparent: true,
    depthWrite: false,
    color: 0xffe399,
    blending: T.AdditiveBlending,
  })
  const lamps = group(scene)
  for (let [x, z] of [
    [-1.1, -1.76],
    [1.17, -1.53],
    [1.8, 4.5],
    [-0.74, 1.6],
    [1.72, 2.48],
    [-4.5, 1],
    [4.4, 0.7],
  ]) {
    cyl(base, x, 0.61, z, 0.047, 0.057, 1.22, wood, 8)
    box(base, x, 1.25, z, 0.216, 0.3, 0.216, 'lamp', 0.032)
    cyl(base, x, 1.46, z, 0.024, 0.221, 0.177, blue, 4)
    const l = at(lamps, new T.Sprite(glow), x, 1.26, z)
    l.scale.setScalar(1.85)
  }
  for (const pos of [
    [-2.3, 1, -1.15],
    [-3.4, 1, -1.36],
    [2.5, 1.3, -1.74],
  ])
    at(lamps, new T.Sprite(glow), ...pos).scale.setScalar(2.37)
  const birds = group(scene)
  for (let i = 0; i < 3; i++) {
    const gu = group(birds, 1.38 * i, 0.45 * sin(i), -0.86 * i, 0)
    oval(gu, 0, 0, 0, 0.16, 0.069, 0.067, white)
    for (const u of [-1, 1]) {
      oval(gu, 0, 0.06, u * 0.21, 0.091, 0.026, 0.24, white).rotation.x = -u * 0.31
      oval(gu, 0.04, 0.11, u * 0.42, 0.055, 0.021, 0.107, 0x344258).rotation.x = u * 0.2
    }
  }
  bake(birds)
  for (let [x, z, sz] of [
    [-7.6, -7, 0.76],
    [-9.8, 1, 0.32],
    [9.2, -6, 0.42],
    [8.55, 4.94, 0.68],
  ]) {
    const g = group(base, x, -0.7, z, -0.24)
    g.scale.setScalar(sz)
    cyl(g, 0, 0, 0, 0.52, 0.3, 0.31, 0xa65532).scale.z = 0.49
    cyl(g, 0, 0.7, 0, 0.022, 0.023, 1.45, wood)
    const sail = new T.BufferGeometry()
    sail.setAttribute('position', new T.Float32BufferAttribute([0, 1.45, 0, 0.49, 0.34, 0, 0, 0.34, 0], 3))
    sail.computeVertexNormals()
    obj(g, sail, 0, 0, 0, white)
    obj(g, sail, 0, 0, 0, gold, -0.66, 0.85, 1)
  }

  // 东岬与栈桥，位于主岛前岸
  const cape = group(scene, -3.12, 0, 5.55)
  cyl(cape, 0, -0.59, 0, 1.73, 2.04, 0.45, 0xffdc8e, 24).scale.z = 0.86
  cyl(cape, 0, -0.25, 0, 1.53, 1.71, 0.34, 0x77ad40, 24).scale.z = 0.83
  cyl(cape, 0, -0.065, 0, 1.51, 1.54, 0.1, 0xb9d454, 24).scale.z = 0.83
  for (let i = 0; i < 8; i++) {
    box(cape, 0.59, 0.025, -1.85 + i * 0.19, 0.74, 0.09, 0.18, tan, 0.025)
  }
  for (const d of [-1, 1])
    for (let i = 0; i < 3; i++) cyl(cape, 0.58 + d * 0.36, 0.12, -1.8 + i * 0.55, 0.046, 0.053, 0.35, wood, 8)
  for (let j = 0; j < 7; j++)
    oval(cape, -1.03 + 0.61 * cos(j), 0.13, 0.63 * sin(j), 0.22, 0.18, 0.21, 0x639746, true)
  let p = group(cape, -0.59, 0, -0.15, 0.13)
  p.scale.setScalar(0.72)
  cyl(p, 0, 0.13, 0, 0.75, 0.81, 0.26, 0x688f96, 16)
  for (let i = 0; i < 4; i++)
    cyl(p, 0, 0.46 + 0.44 * i, 0, 0.585 - 0.069 * i, 0.654 - 0.069 * i, 0.445, i % 2 ? red : white, 18)
  for (let j = 0; j < 6; j++) {
    const a = (j * pi) / 3,
      g = group(p, 0.49 * sin(a), 1.3, 0.49 * cos(a), a)
    box(g, 0, 0, 0, 0.16, 0.26, 0.065, 0x1b636b, 0.02)
  }
  box(p, 0, 0.56, 0.594, 0.35, 0.64, 0.09, blue, 0.04)
  cyl(p, 0, 2.08, 0, 0.652, 0.49, 0.18, dark, 20)
  cyl(p, 0, 2.36, 0, 0.36, 0.36, 0.55, 'lamp', 16)
  for (let j = 0; j < 7; j++)
    cyl(p, 0.374 * sin((6.28 * j) / 7), 2.4, 0.374 * cos((6.28 * j) / 7), 0.03, 0.03, 0.62, dark, 6)
  cyl(p, 0, 2.824, 0, 0.096, 0.61, 0.467, red, 16)
  oval(p, 0, 3.106, 0, 0.11, 0.135, 0.11, gold)
  bake(cape)
  p = group(scene, -2.49, 0, 6.11, 0.83)
  for (let d of [-1, 1]) {
    cyl(p, d * 0.1, 0.4, 0, 0.03, 0.031, 0.78, 0x653c24)
    oval(p, d * 0.1, 0.038, 0.067, 0.059, 0.038, 0.136, 0xec9d15)
  }
  oval(p, 0, 0.837, 0, 0.366, 0.373, 0.534, 0xfffcf1)
  oval(p, 0, 0.98, -0.457, 0.257, 0.146, 0.47, 0xfffaf5).rotation.x = 0.4
  for (const d of [-1, 1]) oval(p, d * 0.252, 0.93, -0.115, 0.197, 0.21, 0.437, 0xd6e8ed)
  beam(p, [0, 0.88, 0.235], [0, 1.24, 0.017], 0.154, white, 12)
  beam(p, [0, 1.24, 0.017], [0, 1.57, 0.25], 0.125, white, 12)
  oval(p, 0, 1.63, 0.295, 0.239, 0.226, 0.292, 0xfffcf1)
  for (const d of [-1, 1]) oval(p, d * 0.165, 1.7, 0.48, 0.046, 0.05, 0.056, dark)
  cyl(p, 0, 1.62, 0.805, 0.015, 0.099, 0.72, 0xf7991a, 10).rotation.x = 1.65
  p.scale.setScalar(0.68)
  const egret = bake(p)
  p = group(scene, -0.66, 0, 1.28, -0.51)
  oval(p, 0, 0.42, 0, 0.466, 0.427, 0.526, tan)
  oval(p, 0, 0.823, 0.29, 0.46, 0.46, 0.42, white)
  for (const d of [-1, 1]) {
    oval(p, d * 0.195, 1.32, 0.21, 0.136, 0.48, 0.121, white).rotation.z = -d * 0.22
    oval(p, d * 0.195, 1.32, 0.307, 0.081, 0.353, 0.059, 0xe79686).rotation.z = -d * 0.22
    oval(p, d * 0.187, 0.852, 0.668, 0.052, 0.068, 0.05, dark)
    oval(p, d * 0.24, 0.135, 0.235, 0.158, 0.131, 0.257, white)
  }
  oval(p, 0, 0.778, 0.72, 0.06, 0.045, 0.045, 0xde8166)
  oval(p, 0, 0.58, -0.48, 0.22, 0.2, 0.21, white)
  p.scale.setScalar(0.77)
  const rabbit = bake(p)
  p = group(scene, -3.3, 0, 6.08)
  p.scale.setScalar(0.62)
  for (let j = 0; j < 9; j++) {
    const a = j * 2.4,
      x = 0.21 * Math.sqrt(j) * cos(a),
      z = 0.21 * Math.sqrt(j) * sin(a),
      y = 0.39 + 0.31 * rand()
    oval(p, x, 0.18, z, 0.3, 0.23, 0.25, [0x51953b, 0x62b246][j % 2], true)
    cyl(p, x, y / 2, z, 0.022, 0.028, y, 0x44834c, 5)
    for (let q = 0; q < 5; q++)
      oval(
        p,
        x + 0.123 * cos((q * tau) / 5),
        y,
        z + 0.123 * sin((q * tau) / 5),
        0.128,
        0.088,
        0.128,
        0xfffdf5,
      )
    oval(p, x, y + 0.068, z, 0.099, 0.088, 0.099, gold)
  }
  const flowers = bake(p)
  const basket = group(scene, 0.98, 0, -1.06)
  cyl(basket, 0, 0.23, 0, 0.47, 0.36, 0.43, wood, 12)
  for (let i = 0; i < 3; i++)
    oval(basket, (i - 1) * 0.215, 0.54, 0, 0.132, 0.17, 0.35, i % 2 ? tan : gold).rotation.x = -0.42
  bake(basket)

  const bob = group(scene, -0.58, -0.65, 7.4)
  oval(bob, 0, 0.12, 0, 0.16, 0.206, 0.16, white)
  oval(bob, 0, 0.229, 0, 0.14, 0.147, 0.14, red)
  cyl(bob, 0, 0.39, 0, 0.03, 0.04, 0.24, wood)
  for (let d of [1, 1.6])
    obj(bob, new T.TorusGeometry(0.34 * d, 0.018, 5, 32), 0, 0.034, 0, white).rotation.x = pi / 2
  bake(bob)
  const rod = group(scene)
  beam(rod, [0.5, 0.1, 6.2], [0.2, 1.57, 6.8], 0.034, wood)
  beam(rod, [0.2, 1.57, 6.8], [-0.58, -0.26, 7.4], 0.011, white)
  bake(rod)
  const pennant = group(scene)
  for (let j = 0; j < 3; j++) {
    const g = group(pennant, 1.18 + 0.42 * j, 0.04, 3.42 + 0.32 * j)
    cyl(g, 0, 0.69, 0, 0.028, 0.032, 1.4, wood)
    box(g, 0.23, 1.24, 0, 0.47, 0.32, 0.04, [blue, red, gold][j])
  }
  bake(pennant)

  const beachStars = Array.from({ length: 3 }, () => {
    const star = group(scene)
    for (let d = 0; d < 5; d++) {
      const arm = group(star, 0, 0, 0, (d * tau) / 5)
      cyl(arm, 0, 0.04, 0.245, 0.026, 0.161, 0.49, 0xff692f, 7).rotation.x = pi / 2
      oval(arm, 0, 0.14, 0.17, 0.038, 0.04, 0.04, white)
    }
    oval(star, 0, 0.06, 0, 0.19, 0.127, 0.19, gold)
    return bake(star)
  })

  // Sailor and island pennants for the storybook.
  function portrait(g) {
    const ink = 0x25374a,
      cap = 0x116485
    oval(g, 0, -0.38, 0, 0.805, 0.88, 0.65, 0xfef6d6)
    oval(g, 0, 0.27, 0, 0.954, 0.88, 0.866, 0xfffaea)
    for (const d of [-1, 1]) {
      oval(g, 0.354 * d, 0.28, 0.797, 0.086, 0.119, 0.067, ink)
      oval(g, 0.352 * d - 0.019, 0.323, 0.859, 0.028, 0.032, 0.025, 0xfffffd)
      oval(g, 0.566 * d, 0.094, 0.691, 0.134, 0.066, 0.052, 0xffad89).rotation.y = d * 0.59
      oval(g, 0.75 * d, -0.54, -0.036, 0.24, 0.52, 0.314, 0xa8cbd5).rotation.z = 0.2 * d
    }
    oval(g, 0, 0.024, 0.813, 0.273, 0.117, 0.241, 0xe67d2c)
    oval(g, 0, 0.11, 0.89, 0.339, 0.129, 0.282, 0xffbb36)
    cyl(g, 0, -0.345, 0, 0.78, 0.86, 0.24, red, 32)
    oval(g, 0.18, -0.474, 0.834, 0.184, 0.154, 0.137, red)
    oval(g, 0.32, -0.682, 0.818, 0.159, 0.286, 0.095, red).rotation.z = 0.44
    const hat = group(g, 0, 1.035, 0, -0.16)
    hat.rotation.z = -0.12
    oval(hat, 0, -0.064, 0.52, 0.764, 0.112, 0.582, ink)
    cyl(hat, 0, 0, 0, 0.814, 0.736, 0.31, cap, 38)
    cyl(hat, 0, 0.073, 0, 0.83, 0.824, 0.05, gold, 38)
    oval(hat, 0, 0.22, 0, 0.98, 0.333, 0.865, 0xfff9df)
    cyl(hat, 0, 0.15, 0.821, 0.213, 0.213, 0.08, tan, 22).rotation.x = pi / 2
    cyl(hat, 0, 0.15, 0.88, 0.173, 0.173, 0.073, gold, 22).rotation.x = pi / 2
    for (const d of [-1, 1]) beam(hat, [0, 0.043, 0.939], [d * 0.098, 0.148, 0.939], 0.026, ink)
    beam(hat, [0, 0.038, 0.938], [0, 0.27, 0.939], 0.026, ink)
    beam(hat, [-0.057, 0.189, 0.938], [0.057, 0.189, 0.938], 0.022, ink)
  }

  const skipper = group(scene, -0.08, 0, 4.15, 0.28)
  const head = group(skipper, 0, 1.33, 0)
  portrait(head)
  for (let d of [-1, 1]) oval(skipper, d * 0.29, 0.15, 0.17, 0.28, 0.16, 0.4, 0xffa52e)
  skipper.scale.setScalar(0.49)
  bake(skipper)
  shade(-0.08, 4.15, 0.57, 0.43)
  bake(base)
  blobLayer()
  const ranch = group(scene)
  for (const x of [...scene.children]) if (![ranch, sea, sky, sun, birds].includes(x)) ranch.add(x)
  let isles = null,
    destination = null,
    ports = null
  function travel(v) {
    destination = v
    ranch.visible = !v
    if (v && !isles) {
      isles = createIsles({ T, group, box, oval, cyl, bake, egret, rabbit, cow, boat, basket, flowers })
      scene.add(isles.shore)
    }
    if (isles) isles.shore.visible = !!v
    if (v) isles.update(v)
  }
  let width = 0,
    height = 0,
    angle = -0.29,
    tilt = 0.64,
    zoom = 1,
    night = 0,
    dusk = 0,
    activeUntil = 0,
    depart = -100,
    lastDraw = 0,
    frame = 0,
    playing = false,
    rendered = 0
  let cb = () => {},
    prior = ''
  const anchors = {
    skipper: [-0.08, 0.77, 4.15],
    harbor: [1.26, 1.4, 6.21],
    egg: [-3.03, 1.19, -0.08],
    wheat: [-2.49, 1.34, 2.9],
    land: [3.05, 1.12, 1.82],
    milk: [2.99, 1.77, 1.88],
    orders: [1.12, 1.12, 6.16],
    mill: [2.87, 3.86, -2.44],
  }
  function project() {
    cam.updateMatrixWorld()
    let pts = {}
    for (const [id, p] of Object.entries(ports || anchors)) {
      const v = V(...p).project(cam)
      pts[id] = [(1 + v.x) * 50, (1 - v.y) * 50]
    }
    beachStars.forEach((o, i) => {
      o.visible = o.userData.available && o.position.x * sin(angle) + o.position.z * cos(angle) > 0.3
      if (o.visible) {
        const v = o.position.clone().project(cam)
        pts['star' + i] = [(1 + v.x) * 50, (1 - v.y) * 50]
      }
    })
    cb(pts)
  }
  function pose() {
    ports = null
    seaMat.uniforms.arch.value = destination ? (destination.map ? 4 : -1) : 0
    if (destination) {
      const { points, scale, x, y, a, t, dx, dz } = isles.frame(destination, width, height)
      if (destination.map) seaMat.uniforms.span.value.set(dx, dz)
      ports = points
      cam.left = -x / scale
      cam.right = (width - x) / scale
      cam.top = y / scale
      cam.bottom = (y - height) / scale
      cam.updateProjectionMatrix()
      cam.position.set(sin(a) * cos(t) * 32, 32 * sin(t) + 0.42, cos(a) * cos(t) * 32)
      cam.lookAt(0, 0.42, 0)
      project()
      return
    }
    const view =
      Math.max(width < 650 ? 15.98 : 16.65, (width / height) * (height < 520 ? 15.65 : 14.15)) / zoom / 2
    cam.left = -view
    cam.right = view
    cam.top = (view * height) / width
    cam.bottom = -cam.top
    cam.updateProjectionMatrix()
    cam.position.set(sin(angle) * cos(tilt) * 32, 32 * sin(tilt) + 0.65, cos(angle) * cos(tilt) * 32)
    cam.lookAt(0, 0.65, 0)
    project()
  }
  function draw(ts) {
    const t = ts / 1000
    seaMat.uniforms.clock.value = t
    birds.position.set(10 * cos(t * 0.071), 2.45 + 0.4 * sin(t), 7.1 * sin(t * 0.071))
    birds.rotation.y = pi * 1.5 - t * 0.071
    birds.rotation.x = 0.17 * sin(t * 2.5)
    if (!destination) animateFarm(t)
    renderer.render(scene, cam)
    lastDraw = ts
    rendered++
  }
  function animateFarm(t) {
    sails.rotation.z = 0.6 + t * 0.34
    skipper.rotation.y = 0.14 + 0.24 * Math.sin(0.95 * t)
    skipper.rotation.z = 0.052 * Math.sin(1.82 * t)
    bot.position.y = 0.11 + 0.07 * sin(t * 1.9)
    bot.position.x = 0.15 + 0.46 * cos(t * 0.6)
    hens.forEach((h, i) => {
      h.rotation.z = 0.045 * sin(2.5 * t + i)
      h.rotation.x = 0.69 * Math.pow(Math.max(0, sin(2 * t + i * 2)), 8)
    })
    cow.rotation.z = 0.027 * sin(t * 1.4)
    rabbit.rotation.y = 0.47 + sin(t * 2.11) * 0.25
    egret.rotation.x = 0.28 * Math.max(0, sin(t * 1.6))
    bob.position.y = -0.65 + 0.036 * sin(t * 2.7)
    boat.rotation.x = 0.07 * sin(t * 1.7)
    boat.position.y = -0.55 + 0.05 * sin(t * 1.9)
    let path = Math.min(1, (t - depart) / 5)
    boat.position.x = 2.98 + 16 * Math.pow(sin(path * pi), 2)
    boat.position.z = 6.58 + 5 * sin(path * pi)
  }
  function resize() {
    width = canvas.clientWidth
    height = canvas.clientHeight
    const f = Math.min(innerWidth < 670 ? 1.7 : 1.4, Math.sqrt(1420000 / (width * height)))
    renderer.setSize(width * f, height * f, false)
    pose()
    if (prior) draw(performance.now())
  }
  function loop(ts) {
    frame = 0
    if (!playing || document.hidden || ts > activeUntil) return
    // Let the sea settle after 5 s; direct camera input still draws immediately.
    const interval = destination?.map ? 96 : ts > activeUntil - 10000 ? 96 : 41
    if (ts - lastDraw >= interval) draw(ts)
    frame = requestAnimationFrame(loop)
  }
  function live(v) {
    playing = v
    activeUntil = performance.now() + 15000
    if (!v || document.hidden) {
      cancelAnimationFrame(frame)
      frame = 0
    } else if (!frame) frame = requestAnimationFrame(loop)
  }
  document.addEventListener('visibilitychange', () => live(playing), { signal })
  function state(v) {
    const key = JSON.stringify(v)
    if (key === prior) return
    prior = key
    const light = v.destination?.tone ?? v.phase
    travel(v.destination)
    night = light === 2 ? 1 : 0
    dusk = light === 1 ? 1 : 0
    seaMat.uniforms.night.value = night
    seaMat.uniforms.dusk.value = dusk
    sky.intensity = [1.65, 1.55, 1.4][light]
    sun.intensity = [2.18, 2.34, 1.11][light]
    sky.color.set([0xfffaff, 0xffcbeb, 0xa8acff][light])
    sky.groundColor.set([0xffcd9a, 0xffad65, 0x976994][light])
    sun.color.set([0xffe2ad, 0xffad63, 0x7dbbff][light])
    sun.position.set(-10, [15, 6, 11][light], 6)
    lightMat.color.set([0x9fdcd6, 0xffca52, 0xffbf4c][light])
    lamps.visible = !!light
    beachStars.forEach((o, i) => {
      const a = (v.drift || 0) + (i * tau) / 3
      const [x, z] = coast(a, 7.98)
      o.position.set(x, -0.446, z)
      o.userData.available = !!v.hunt && !(v.picked & (1 << i))
    })
    cape.visible = flowers.visible = !!v.cape
    egret.visible = !!v.cape && !!v.egret
    rabbit.visible = !!v.rabbit
    basket.visible = !!v.bread
    bob.visible = rod.visible = !!v.fishing
    skipper.visible = !v.hunt && !v.fishing
    pennant.visible = !!v.flags
    boat.visible = !v.atSea
    dairy.visible = v.cow
    bot.visible = v.bot
    milk.visible = v.cow && v.milk
    eggs.visible = v.egg
    wheat.visible = v.wheat
    sprout.visible = !v.wheat
    renderer.shadowMap.needsUpdate = true
    pose()
    draw(performance.now())
  }
  // Scene changes apply the new camera with state(), without drawing the old scene.
  function aim(a = -0.29, h = 0.64, z = 1) {
    angle = a
    tilt = h
    zoom = z
    prior = ''
  }
  function view(a = -0.29, h = 0.64, z = 1) {
    angle = a
    tilt = h
    zoom = z
    pose()
    live(playing)
    draw(performance.now())
  }
  signal.addEventListener(
    'abort',
    () => {
      live(false)
      scene.traverse((o) => {
        o.geometry?.dispose()
        if (o.material) {
          o.material.map?.dispose()
          o.material.dispose()
        }
      })
      sun.shadow.dispose()
      renderer.dispose()
      renderer.forceContextLoss()
    },
    { once: true },
  )
  resize()
  return {
    resize,
    state,
    live,
    aim,
    view,
    move: (x, y, z) =>
      view(angle + x, Math.min(1.15, Math.max(0.36, tilt + y)), Math.max(0.78, Math.min(1.75, zoom * z))),
    ship: () => {
      if (playing) depart = performance.now() / 1000
    },
    on: (f) => {
      cb = f
      project()
    },
    stats: () => ({
      frames: rendered,
      tris: renderer.info.render.triangles,
      calls: renderer.info.render.calls,
    }),
  }
}
