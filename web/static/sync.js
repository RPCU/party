// The server's clock, and a YouTube player that follows it.

// Clock measures how far this computer's clock is from the server's. The
// quickest answers say it best, so a slow one changes nothing.
export class Clock {
  samples = []
  offset = 0
  async start() {
    for (let i = 0; i < 6; i++) await this.ping()
    setInterval(() => this.ping(), 15000)
    document.addEventListener('visibilitychange', () => { if (!document.hidden) this.ping() })
  }
  local() { return performance.timeOrigin + performance.now() }
  now() { return this.local() + this.offset }
  async ping() {
    // After the computer slept, the old measures are worth nothing.
    const slip = Date.now() - this.local()
    if (this.slip !== undefined && Math.abs(slip - this.slip) > 250) this.samples = []
    this.slip = slip
    try {
      const a = this.local()
      const res = await fetch('/api/time', { cache: 'no-store' })
      const b = this.local()
      const { now } = await res.json()
      this.samples.push({ trip: b - a, offset: now - (a + b) / 2 })
      if (this.samples.length > 12) this.samples.shift()
      this.offset = this.samples.reduce((x, y) => (y.trip < x.trip ? y : x)).offset
      this.trip = Math.min(...this.samples.map(s => s.trip))
    } catch { /* offline: keep the last measure */ }
  }
}

// position is where the party is, in seconds.
export function position(s, now) {
  let p = s.position + (s.running ? Math.max(0, now - s.at) / 1000 : 0)
  if (s.media?.length) p = Math.min(p, s.media.length)
  return p
}

const UNSTARTED = -1, ENDED = 0, PLAYING = 1, PAUSED = 2, BUFFERING = 3
const median = list => [...list].sort((a, b) => a - b)[list.length >> 1]

let api
function youtube() {
  api ??= new Promise((ok, no) => {
    window.onYouTubeIframeAPIReady = () => ok(window.YT)
    const s = document.createElement('script')
    s.src = 'https://www.youtube.com/iframe_api'
    s.onerror = () => { api = undefined; no(new Error('YouTube is blocked here')) }
    document.head.append(s)
  })
  return api
}

// Player keeps YouTube's player where the party is.
//
// A new video or a jump goes through "prime": play it muted until it really
// plays, stop, go back to the start, and only then say ready. The common start is
// then instant, and advertisements are over before it.
export class Player {
  phase = 'off' // off, prime, ready (stopped at the right place), live, broken
  rev = -1
  drift = null
  lag = 0.12 // how long a start takes here, learned
  errors = []
  commanded = 0

  constructor(box, clock, on) {
    this.clock = clock
    this.on = on // ready(rev, ready, length), ended(rev), blocked(bool), silent(bool), broken(), user(playing), moved(seconds)
    this.box = box
    this.volume = Number(localStorage.getItem('volume') ?? 80)
  }

  async open() {
    const YT = await youtube()
    if (this.closed) return
    const el = document.createElement('div')
    this.box.replaceChildren(el)
    await new Promise(ok => {
      const yt = new YT.Player(el, {
        width: '100%', height: '100%',
        // YouTube's own bar: only its menu can change the quality and subtitles.
        playerVars: { controls: 1, fs: 0, disablekb: 1, playsinline: 1, rel: 0, iv_load_policy: 3, origin: location.origin },
        // Before onReady the player has no methods: this.yt stays unset till then.
        events: { onReady: () => ok(this.yt = yt), onStateChange: e => this.yt && this.state(e.data), onError: e => this.yt && this.fail(e.data) },
      })
    })
    if (this.closed) return this.yt.destroy()
    this.yt.setVolume(this.volume)
    this.timer = setInterval(() => this.tick(), 100)
    if (this.s) this.update(this.s)
  }

  close() {
    this.closed = true
    clearInterval(this.timer)
    clearTimeout(this.kick)
    this.yt?.destroy()
    this.box.replaceChildren()
  }

  setVolume(v) {
    this.volume = v
    localStorage.setItem('volume', v)
    this.yt?.setVolume(v)
  }

  // park stops everything until the next update: the party plays elsewhere.
  park() {
    this.s = null
    this.rev = -1
    this.video = null
    this.phase = 'off'
    clearTimeout(this.kick)
    clearTimeout(this.slow)
    if (!this.yt) return
    this.settle()
    this.mark()
    this.yt.stopVideo()
  }

  // mine is what the server says of this player.
  update(s, mine) {
    this.s = s
    if (!this.yt || !s?.media) return
    if (s.rev !== this.rev) {
      const next = s.media.id !== this.video
      this.rev = s.rev
      this.video = s.media.id
      this.prime(next)
    } else if (this.phase === 'live' && !s.running) {
      // Everyone stops at the same picture. Whoever was loading loads on.
      if (this.loading) this.prime(false)
      else this.halt()
    }
    // The connection was cut for a while: the server forgot this player, which
    // has nothing to load.
    if (['loading', 'behind'].includes(mine) && !this.loading && ['ready', 'live'].includes(this.phase)) this.tell(true)
    this.schedule()
  }

  goal() { return position(this.s, this.clock.now()) }

  prime(load) {
    clearTimeout(this.kick)
    this.phase = 'prime'
    this.since = performance.now()
    this.loading = false
    this.errors = []
    this.settle()
    this.yt.mute()
    const at = this.goal()
    this.mark()
    if (load) this.yt.loadVideoById({ videoId: this.video, startSeconds: at })
    else { this.yt.seekTo(at, true); this.yt.playVideo() }
  }

  mark() { this.commanded = performance.now() }
  settle() { clearTimeout(this.burst); if (this.rate && this.rate !== 1) this.yt.setPlaybackRate(1); this.rate = 1 }

  halt() {
    this.phase = 'ready'
    this.settle()
    this.errors = []
    this.mark()
    this.yt.pauseVideo()
    this.yt.seekTo(this.s.position, true)
  }

  tell(ready) { this.on.ready(this.rev, ready, this.live() ? 0 : this.yt.getDuration() || 0) }
  live() { return this.yt.getVideoData?.()?.isLive === true }

  // schedule starts the video so that its first picture shows at the agreed time.
  schedule() {
    clearTimeout(this.kick)
    if (this.phase !== 'ready' || !this.s.running) return
    const wait = this.s.at - this.clock.now() - this.lag * 1000
    this.kick = setTimeout(() => this.go(), Math.max(0, wait))
  }

  go() {
    if (this.phase !== 'ready' || !this.s.running) return
    this.phase = 'live'
    this.started = this.clock.now()
    this.fresh = true
    this.errors = []
    this.quiet = performance.now() + 500
    this.mark()
    if (this.goal() - this.yt.getCurrentTime() > 1.5) this.yt.seekTo(this.goal() + this.lag, true)
    this.yt.playVideo()
  }

  state(v) {
    this.yts = v
    if (!this.s?.media) return
    if (v === PLAYING) {
      this.on.blocked(false)
      if (this.phase === 'prime') {
        if (!this.silent) this.yt.unMute()
        if (this.s.running) { // others already play: catch up with them
          this.phase = 'live'
          this.quiet = performance.now() + 300
          this.mark()
          this.yt.seekTo(this.goal() + this.lag, true)
        } else this.halt()
        this.tell(true)
        this.schedule()
      } else if (this.phase === 'live' && this.loading) {
        this.loading = false
        this.quiet = performance.now() + 300
        this.tell(true)
      } else if (this.phase === 'ready' && this.byHand()) this.on.user(true)
      else if (this.phase === 'ready' && performance.now() - this.commanded > 600) this.halt()
    }
    clearTimeout(this.slow)
    if (v === BUFFERING && this.phase === 'live') {
      this.slow = setTimeout(() => {
        if (this.yts === BUFFERING && this.phase === 'live') { this.loading = true; this.tell(false) }
      }, 1200)
    }
    if (v === PAUSED && this.phase === 'live' && this.s.running && performance.now() - this.commanded > 600) {
      if (this.byHand()) this.on.user(false)
      else { this.mark(); this.yt.playVideo() }
    }
    if (v === ENDED && this.phase === 'live') this.on.ended(this.rev)
  }

  // byHand tells a click on the video from what browsers do by themselves.
  byHand() { return !document.hidden && document.activeElement === this.yt.getIframe() && performance.now() - this.commanded > 600 }

  // fail tries once more: some errors pass, a forbidden video stays forbidden.
  fail(code) {
    this.code = code
    if (this.failed !== this.rev && this.s?.media && ![100, 101, 150].includes(code)) {
      this.failed = this.rev
      setTimeout(() => this.s?.media && this.prime(true), 800)
      return
    }
    this.phase = 'broken'
    this.on.broken()
  }

  tick() {
    if (!this.s?.media || !this.yt.getCurrentTime) return
    if (this.phase === 'prime') {
      const stuck = performance.now() - this.since
      if (stuck > 3500 && [UNSTARTED, PAUSED, 5].includes(this.yts ?? UNSTARTED)) this.on.blocked(true)
      // A player that loads for ever is started again from scratch.
      if (stuck > 9000 && this.yts === BUFFERING) this.prime(true)
      return
    }
    if (this.phase === 'live' && this.s.running && [UNSTARTED, PAUSED, 5].includes(this.yts)) this.insist()
    const t = this.yt.getCurrentTime()
    // Nothing but a hand on YouTube's bar makes the time jump.
    const now = performance.now(), before = this.seen
    this.seen = { t, now }
    if (before && this.byHand() && now - this.commanded > 1500 && Math.abs(t - before.t) > 1.5 + (now - before.now) / 1000) {
      this.mark()
      this.errors = []
      this.on.moved(t)
      return
    }
    if (this.phase !== 'live' || this.yts !== PLAYING || t === this.last) { this.last = t; return }
    this.last = t
    if (this.live() || !this.s.running || performance.now() < (this.quiet ?? 0)) return
    this.errors.push(t - this.goal())
    if (this.errors.length > 5) this.errors.shift()
    if (this.errors.length < 4) return
    const off = this.drift = median(this.errors)
    const start = this.fresh
    if (this.fresh) { // what a start costs here, for the next one
      this.fresh = false
      if (Math.abs(off) < 0.6 && !this.tries) this.lag = Math.min(0.8, Math.max(0, this.lag - off * 0.6))
    }
    if (Math.abs(off) < 0.07) return
    this.errors = []
    if (Math.abs(off) > (start ? 0.4 : 1.5)) {
      this.quiet = performance.now() + 1200
      this.mark()
      this.yt.seekTo(this.goal() + this.lag, true)
      return
    }
    // A short time a little faster or slower: nobody notices, a jump they would.
    const rate = off > 0 ? 0.75 : 1.25
    const wait = Math.abs(off) / 0.25 * 1000
    this.rate = rate
    this.yt.setPlaybackRate(rate)
    this.quiet = performance.now() + wait + 400
    this.burst = setTimeout(() => this.settle(), wait)
  }

  // insist plays again what the browser stopped. A browser that wants a click
  // before sound gets no sound: the picture stays with the others meanwhile.
  insist() {
    if (this.clock.now() < this.s.at || performance.now() - this.commanded < 700 || this.byHand()) return
    this.tries = (this.tries ?? 0) + 1
    if (this.tries > 1) { this.yt.mute(); this.silent = true; this.on.silent(true) }
    this.quiet = performance.now() + 600
    this.errors = []
    this.fresh = true
    this.mark()
    this.yt.seekTo(this.goal() + this.lag, true)
    this.yt.playVideo()
  }

  // sound is called from a click.
  sound() {
    this.silent = false
    this.tries = 0
    this.on.silent(false)
    this.yt.unMute()
    this.yt.setVolume(this.volume)
  }

  retry() { this.sound(); this.prime(true) }

  // reset loads the video from scratch. The others wait as for any loading.
  reset() {
    if (!this.yt || !this.s?.media) return
    this.tell(false)
    this.failed = undefined
    this.retry()
  }
}
