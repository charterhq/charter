// The geometry of the agent cube, the same as the app draws it (web/src/components/agents/Cube.tsx, keep
// them in step): the cube is turned in 3D, projected, its outline rounded; the sides are shaded by a
// light, the face lives on the left side and blinks. Pure: the page renders the first frame at build
// time with it, and cube.ts redraws the same SVG in the browser.

type V3 = [number, number, number]
const DEG = Math.PI / 180
const TILT = 32 * DEG
const BASE_YAW = -30 * DEG
const LIGHT = [-0.45, 0.75, 0.48]
const TAU = Math.PI * 2
const sin = Math.sin

const SIDES: { n: V3; u: V3; v: V3 }[] = [0, 1, 2, 3, 4].map((i) => {
  if (i === 4) return { n: [0, 1, 0], u: [1, 0, 0], v: [0, 0, -1] }
  const a = (i * Math.PI) / 2
  const s = Math.round(sin(a))
  const c = Math.round(Math.cos(a))
  return { n: [s, 0, c], u: [c, 0, -s], v: [0, 1, 0] }
})
const CORNERS = [
  [-1, 1],
  [1, 1],
  [1, -1],
  [-1, -1],
]
const dot3 = (a: V3, b: number[]) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2]
function turnOf(yaw: number, roll: number, pitch: number) {
  const cy = Math.cos(yaw), sy = Math.sin(yaw), cr = Math.cos(roll), sr = Math.sin(roll), cp = Math.cos(pitch), sp = Math.sin(pitch)
  const ct = Math.cos(TILT), st = Math.sin(TILT)
  return ([x, y, z]: V3 | number[]): V3 => {
    const x1 = x * cy + z * sy
    const z1 = -x * sy + z * cy
    const x2 = x1 * cr - y * sr
    const y2 = x1 * sr + y * cr
    const y3 = y2 * cp - z1 * sp
    const z3 = y2 * sp + z1 * cp
    return [x2, y3 * ct - z3 * st, y3 * st + z3 * ct]
  }
}
const LIGHT0 = dot3(turnOf(BASE_YAW, 0, 0)(SIDES[0].n), LIGHT)
const r2 = (x: number) => (Math.round(x * 10) / 10).toString()

function hull(pts: [number, number][]) {
  const s = [...pts].sort((a, b) => a[0] - b[0] || a[1] - b[1])
  const cross = (o: number[], a: number[], b: number[]) => (a[0] - o[0]) * (b[1] - o[1]) - (a[1] - o[1]) * (b[0] - o[0])
  const lo: [number, number][] = []
  for (const p of s) {
    while (lo.length >= 2 && cross(lo[lo.length - 2], lo[lo.length - 1], p) <= 1e-6) lo.pop()
    lo.push(p)
  }
  const hi: [number, number][] = []
  for (let i = s.length - 1; i >= 0; i--) {
    const p = s[i]
    while (hi.length >= 2 && cross(hi[hi.length - 2], hi[hi.length - 1], p) <= 1e-6) hi.pop()
    hi.push(p)
  }
  return lo.slice(0, -1).concat(hi.slice(0, -1))
}
function rounded(poly: [number, number][], radius: number) {
  let d = ''
  const n = poly.length
  poly.forEach((p, i) => {
    const a = poly[(i + n - 1) % n]
    const b = poly[(i + 1) % n]
    const ax = a[0] - p[0], ay = a[1] - p[1], bx = b[0] - p[0], by = b[1] - p[1]
    const la = Math.hypot(ax, ay) || 1, lb = Math.hypot(bx, by) || 1
    const angle = Math.acos(Math.max(-1, Math.min(1, (ax * bx + ay * by) / (la * lb))))
    const cut = Math.min(radius / Math.tan(angle / 2 || 1e-6), la / 2, lb / 2)
    d += `${i ? 'L' : 'M'}${r2(p[0] + (ax / la) * cut)} ${r2(p[1] + (ay / la) * cut)}Q${r2(p[0])} ${r2(p[1])} ${r2(p[0] + (bx / lb) * cut)} ${r2(p[1] + (by / lb) * cut)}`
  })
  return d + 'Z'
}

const LOOK = { S: 28, cy: 51, radius: 8.4, eyeX: 16, eyeY: -4, eyeW: 14, eyeH: 24 }
const BLINKS = [3.1, 4.4, 0.34, 3.7, 2.6, 4.9]
const CYCLE = BLINKS.reduce((s, x) => s + x, 0)
function blinkAt(clock: number) {
  let t = clock % CYCLE
  for (const gap of BLINKS) {
    if (t < gap) return t < 0.16 ? Math.sin((Math.PI * t) / 0.16) : 0
    t -= gap
  }
  return 0
}

export type Shape = {
  outline: string
  sides: ({ d: string; fill: string } | null)[]
  face: string
  // false while the face is turned away
  faces: boolean
  eyes: { x: string; y: string; width: string; height: string; rx: string }[]
}

// The cube at time t (seconds): idle breathing – a slow drift in three axes, the gaze wanders, a blink
// now and then; sway adds a slow turn left and right, in degrees. look is where the cube looks, -1 to 1
// on both axes: only the site has it, for the cubes that follow the pointer. turn and jump
// are the joy of a cube: a whole turn in degrees and a hop in halves of the cube.
export function shape(t: number, seed: number, sway = 0, look = { x: 0, y: 0, turn: 0, jump: 0 }): Shape {
  const clock = t + seed
  const yaw = BASE_YAW + (4 * sin((TAU * clock) / 7.1) + sway * sin((TAU * clock) / 9) + 12 * look.x + look.turn) * DEG
  const roll = 2.4 * sin((TAU * clock) / 5.5 + 0.7) * DEG
  const pitch = 1.6 * sin((TAU * clock) / 6.3 + 2) * DEG
  const lift = 0.04 * sin((TAU * clock) / 3.8) + look.jump
  const gx = 0.15 * sin((TAU * clock) / 8.7 + 0.4)
  const gy = 0.06 * sin((TAU * clock) / 6.1 + 1.1)
  const turn = turnOf(yaw, roll, pitch)
  const L = LOOK
  const S = L.S
  const X = (x: number) => 50 + S * x
  const Y = (y: number) => L.cy - S * lift - S * y

  const corners: [number, number][] = []
  for (let i = 0; i < 8; i++) {
    const v = turn([i & 1 ? 1 : -1, i & 2 ? 1 : -1, i & 4 ? 1 : -1])
    corners.push([X(v[0]), Y(v[1])])
  }
  const sides = SIDES.map(({ n, u, v }) => {
    const nv = turn(n)
    if (nv[2] <= 0) return null
    let d = ''
    CORNERS.forEach(([a, b], j) => {
      const p = turn([n[0] + a * u[0] + b * v[0], n[1] + a * u[1] + b * v[1], n[2] + a * u[2] + b * v[2]])
      d += `${j ? 'L' : 'M'}${r2(X(p[0]))} ${r2(Y(p[1]))}`
    })
    const l = dot3(nv, LIGHT) - LIGHT0
    const pct = 4 * Math.round(Math.min(25, (Math.abs(l) / 0.63) * 25))
    const fill = pct === 0 ? 'var(--cube-front)' : `color-mix(in oklab, var(--cube-front), var(${l > 0 ? '--cube-top' : '--cube-side'}) ${pct}%)`
    return { d: d + 'Z', fill }
  })
  const { n: fn, u, v } = SIDES[0]
  const cu = turn(u), cv = turn(v), cn = turn(fn)
  const s = S / 50
  const face = `matrix(${[s * cu[0], -s * cu[1], -s * cv[0], s * cv[1], X(cn[0]), Y(cn[1])].map((x) => x.toFixed(4)).join(' ')})`
  const h = Math.max(0.3 * L.eyeW, L.eyeH * (1 - blinkAt(clock)))
  const eyes = [-1, 1].map((side) => {
    const cx = side * L.eyeX + gx * 6 + 7 * look.x
    const cy = L.eyeY + gy * 6 - 7 * look.y
    return { x: r2(cx - L.eyeW / 2), y: r2(cy - h / 2), width: r2(L.eyeW), height: r2(h), rx: r2(L.eyeW / 2) }
  })
  return { outline: rounded(hull(corners), L.radius), sides, face, faces: cn[2] > 0, eyes }
}
