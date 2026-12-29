// The chat of a party. Messages are only ever set as text.

const most = 100

export class Chat {
  constructor(on) {
    const { h, icon } = on
    this.on = on
    this.lines = new Map()
    this.unread = 0
    this.log = h('ul', { className: 'log', role: 'log', 'aria-label': 'Messages', tabIndex: 0 })
    this.input = h('input', { type: 'text', className: 'field', maxLength: 500, placeholder: 'Say something', 'aria-label': 'Your message', autocomplete: 'off', enterKeyHint: 'send' })
    this.over = h('input', { type: 'checkbox', checked: localStorage.getItem('chat-over') === 'yes', onchange: e => localStorage.setItem('chat-over', e.target.checked ? 'yes' : 'no') })
    this.overRow = h('label', { className: 'check', hidden: true }, this.over, 'Show messages over the video')
    this.words = h('div', { className: 'words' })
    on.over.append(this.words)
    this.box = h('section', { className: 'chat' }, h('h2', {}, 'Chat'), this.log,
      h('form', { onsubmit: e => { e.preventDefault(); this.say() } }, this.input, h('button', { className: 'icon-btn', type: 'submit', title: 'Send', 'aria-label': 'Send' }, icon('up'))),
      this.overRow)
  }

  // watch knows whether someone can see the messages.
  watch() {
    new IntersectionObserver(([e]) => { this.seen = e.isIntersecting; this.on.away(!this.seen); this.read() }, { threshold: 0.4 }).observe(this.log)
    document.addEventListener('visibilitychange', () => this.read())
    document.addEventListener('fullscreenchange', () => this.read())
  }

  get looking() { return this.seen && !document.hidden && !document.fullscreenElement }

  read() {
    if (!this.looking || !this.unread) return
    this.unread = 0
    this.on.unread(0)
  }

  show() {
    this.box.scrollIntoView({ block: 'center' })
    this.input.focus({ preventScroll: true })
  }

  video(on) { this.overRow.hidden = !on }

  async say() {
    const text = this.input.value.trim()
    if (!text || this.busy) return
    this.busy = true
    // What couldn't be sent stays in the box.
    if (await this.on.send('say', { text }) && this.input.value.trim() === text) this.input.value = ''
    this.busy = false
    this.log.scrollTop = this.log.scrollHeight
  }

  // all is everything there is, also after the connection was lost.
  all(list) {
    const known = this.lines.size, last = Math.max(0, ...this.lines.keys())
    this.lines.clear()
    this.log.replaceChildren()
    for (const l of list) this.put(l)
    this.log.scrollTop = this.log.scrollHeight
    if (known) this.count(list.filter(l => l.id > last && l.user !== this.on.me).length)
  }

  add(l) {
    if (this.lines.has(l.id)) return
    const { log } = this, down = log.scrollHeight - log.scrollTop - log.clientHeight < 60
    this.put(l)
    if (this.lines.size > most) this.remove(this.lines.keys().next().value)
    if (down || l.user === this.on.me) log.scrollTop = log.scrollHeight
    if (l.user !== this.on.me) this.count(1)
    this.on.sound(l.user === this.on.me ? 'sent' : 'message')
    if (this.over.checked && !this.overRow.hidden) this.float(l)
  }

  count(n) {
    if (!n || this.looking) return
    this.unread += n
    this.on.unread(this.unread)
  }

  put(l) {
    const { h, icon, clip, me } = this.on
    const el = h('li', { className: l.user === me ? 'me' : '' },
      h('b', {}, l.name), h('time', { dateTime: new Date(l.at).toISOString() }, new Date(l.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })),
      l.place !== undefined && h('small', { title: `Where the party was in ${l.media}` }, icon('play'), clip(l.place)), h('p', {}, l.text),
      h('button', { className: 'icon-btn delete', type: 'button', title: 'Delete for everyone', 'aria-label': `Delete ${l.name}'s message`, onclick: () => this.on.send('unsay', { line: l.id }) }, icon('x')))
    this.lines.set(l.id, { el, user: l.user })
    this.log.append(el)
    this.draw()
  }

  remove(id) {
    this.lines.get(id)?.el.remove()
    this.lines.delete(id)
    this.words.querySelector(`[data-id="${Number(id)}"]`)?.remove()
  }

  // draw offers to delete only what someone may delete.
  draw() {
    const host = this.on.host()
    for (const { el, user } of this.lines.values()) el.querySelector('.delete').hidden = !host && user !== this.on.me
  }

  float(l) {
    const el = this.on.h('p', {}, this.on.h('b', {}, `${l.name}: `), l.text)
    el.dataset.id = l.id
    this.words.append(el)
    setTimeout(() => el.remove(), 7000)
    while (this.words.children.length > 4) this.words.firstChild.remove()
  }
}
