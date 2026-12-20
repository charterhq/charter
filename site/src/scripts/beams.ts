// The grainy light of the hero, drawn once into a canvas: bands of gradient, then every pixel kept or
// dropped by chance in proportion to its brightness, which gives the stippled edge. After that only
// the canvas moves, which costs the GPU nothing (a live SVG filter here took a phone down to 0 fps).
export function drawBeams(): HTMLCanvasElement | null {
  const box = document.querySelector<HTMLElement>('.beams-in')
  if (!box) return null
  const scale = innerWidth < 700 ? 0.5 : 0.75
  const w = Math.ceil(box.clientWidth * scale)
  const h = Math.ceil(box.clientHeight * scale)
  const canvas = document.createElement('canvas')
  canvas.width = w
  canvas.height = h
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  for (const band of box.querySelectorAll<HTMLElement>('i')) {
    const cs = getComputedStyle(band)
    const x = (parseFloat(cs.getPropertyValue('--x')) / 100) * w
    const bw = (parseFloat(cs.getPropertyValue('--w')) / 100) * innerWidth * scale
    ctx.save()
    ctx.translate(x + bw / 2, h / 2)
    ctx.rotate((38 * Math.PI) / 180)
    const g = ctx.createLinearGradient(-bw / 2, 0, bw / 2, 0)
    const stops = band.classList.contains('coral')
      ? ['rgba(0,0,0,0)', '#7a2a2a', '#cf6f6a', 'rgba(0,0,0,0)']
      : ['rgba(0,0,0,0)', '#0e3f86', '#2f7de1', '#8cc8ff', 'rgba(0,0,0,0)']
    stops.forEach((c, k) => g.addColorStop(k / (stops.length - 1), c))
    ctx.globalAlpha = parseFloat(cs.getPropertyValue('--o'))
    ctx.fillStyle = g
    ctx.fillRect(-bw / 2, -h, bw, h * 2)
    ctx.restore()
  }
  const img = ctx.getImageData(0, 0, w, h)
  const d = img.data
  for (let p = 0; p < d.length; p += 4) {
    const a = d[p + 3] / 255
    if (a === 0) continue
    d[p + 3] = Math.random() < Math.pow(a, 0.7) ? 255 * Math.min(1, 0.35 + a) : 255 * a * 0.15
  }
  ctx.putImageData(img, 0, 0)
  box.append(canvas)
  return canvas
}
