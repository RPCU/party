// Small sounds for messages and reactions, made here: no files to load.

// A tone: [from, to (Hz), start, length (s), loudness, shape]. A rustle, for what
// isn't a note: { rustle: [pitch, start, length, loudness] }.
const recipes = {
  sent: [[520, 780, 0, .09, .5]],
  message: [[660, 660, 0, .12, .7], [880, 880, .1, .2, .7]],
  '😂': [[620, 700, 0, .07, .6], [740, 820, .09, .07, .6], [620, 700, .18, .07, .6], [740, 880, .27, .1, .6]],
  '😱': [[380, 1150, 0, .32, .5, 'triangle']],
  '❤️': [[150, 90, 0, .13, 1.4], [150, 80, .2, .18, 1.4]],
  '👏': [0, .1, .19, .3].map(at => ({ rustle: [1500, at, .06, 3] })),
  '😢': [[560, 430, 0, .2, .6], [430, 270, .2, .36, .6]],
  '🔥': [{ rustle: [420, 0, .5, 4] }, { rustle: [2600, .12, .22, 1] }],
}

// ring puts one sound in ctx, from now.
export function ring(ctx, name) {
  const now = ctx.currentTime
  for (const part of recipes[name] ?? []) {
    const gain = ctx.createGain()
    let source, at, long, loud
    if (part.rustle) {
      let pitch
      [pitch, at, long, loud] = part.rustle
      const noise = ctx.createBuffer(1, Math.ceil(ctx.sampleRate * long), ctx.sampleRate)
      noise.getChannelData(0).forEach((_, i, all) => { all[i] = Math.random() * 2 - 1 })
      const filter = ctx.createBiquadFilter()
      filter.type = 'bandpass'
      filter.frequency.value = pitch
      source = ctx.createBufferSource()
      source.buffer = noise
      source.connect(filter).connect(gain)
    } else {
      let from, to, shape
      [from, to, at, long, loud, shape = 'sine'] = part
      source = ctx.createOscillator()
      source.type = shape
      source.frequency.setValueAtTime(from, now + at)
      source.frequency.exponentialRampToValueAtTime(to, now + at + long)
      source.connect(gain)
    }
    // In and out softly, without a click. Quiet: a film is on.
    gain.gain.setValueAtTime(0.0001, now + at)
    gain.gain.exponentialRampToValueAtTime(loud * .18, now + at + Math.min(.015, long / 4))
    gain.gain.exponentialRampToValueAtTime(0.0001, now + at + long)
    gain.connect(ctx.destination)
    source.start(now + at)
    source.stop(now + at + long)
  }
}

export class Sounds {
  constructor() {
    this.on = localStorage.getItem('sounds') !== 'no'
    this.last = 0
    // Browsers allow sound only once the page was touched.
    for (const kind of ['pointerdown', 'keydown']) addEventListener(kind, () => this.wake(), { capture: true, passive: true })
  }

  wake() {
    if (!this.on || !window.AudioContext) return
    this.ctx ??= new AudioContext()
    if (this.ctx.state !== 'running') this.ctx.resume().catch(() => {})
  }

  set(on) {
    this.on = on
    localStorage.setItem('sounds', on ? 'yes' : 'no')
    this.wake()
    this.play('message')
  }

  // Many at once are one sound, not a wall of noise. What comes while the browser
  // allows none is dropped: it must not all ring later.
  play(name) {
    const now = performance.now()
    if (!this.on || this.ctx?.state !== 'running' || now - this.last < 120) return
    this.last = now
    ring(this.ctx, name)
  }
}
