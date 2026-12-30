import { Clock, Player, position } from './sync.js'
import { quick } from './quick.js'
import { Chat } from './chat.js'
import { Sounds } from './sounds.js'
import { here } from './convert.js'

const $ = id => document.getElementById(id)
const main = $('main')

function h(tag, props = {}, ...children) {
  const el = document.createElement(tag)
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null || v === false) continue
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v)
    else if (k in el && k !== 'list') el[k] = v
    else el.setAttribute(k, v === true ? '' : v)
  }
  el.append(...children.flat().filter(c => c !== null && c !== undefined && c !== false))
  return el
}

const paths = {
  play: 'M7 4.5v15l12-7.5z', pause: 'M8 5v14M16 5v14', stop: 'M6 6h12v12H6z', next: 'M5 5l10 7-10 7zM19 5v14', up: 'M12 19V6M6 12l6-6 6 6',
  back: 'M4 12a8 8 0 108-8c-2.6 0-4.6 1-6.2 2.8M5.5 3v4h4', ahead: 'M20 12a8 8 0 11-8-8c2.6 0 4.6 1 6.2 2.8M18.5 3v4h-4', phone: 'M8 3h8a1.5 1.5 0 011.5 1.5v15A1.5 1.5 0 0116 21H8a1.5 1.5 0 01-1.5-1.5v-15A1.5 1.5 0 018 3zM11 18h2',
  chat: 'M5 5h14a1.5 1.5 0 011.5 1.5v9A1.5 1.5 0 0119 17h-7l-5 4v-4H5a1.5 1.5 0 01-1.5-1.5v-9A1.5 1.5 0 015 5z', x: 'M6 6l12 12M18 6L6 18', pen: 'M4 20l1-4L16.5 4.5a2.1 2.1 0 013 3L8 19z', sun: 'M12 4V2M12 22v-2M4 12H2M22 12h-2M6 6L4.5 4.5M19.5 19.5L18 18M18 6l1.5-1.5M4.5 19.5L6 18M12 8a4 4 0 100 8 4 4 0 000-8z',
  moon: 'M20 14.5A8.5 8.5 0 119.5 4a7 7 0 0010.5 10.5z', full: 'M4 9V4h5M15 4h5v5M20 15v5h-5M9 20H4v-5', small: 'M9 4v5H4M20 9h-5V4M15 20v-5h5M4 15h5v5', sound: 'M4 9.5v5h3.5L12 18.5v-13L7.5 9.5zM16 9a4.5 4.5 0 010 6', link: 'M10 14a4 4 0 005.7 0l3-3a4 4 0 00-5.7-5.7l-1 1M14 10a4 4 0 00-5.7 0l-3 3A4 4 0 0011 18.7l1-1',
}
function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('class', 'i')
  svg.setAttribute('aria-hidden', 'true')
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path')
  p.setAttribute('d', paths[name])
  svg.append(p)
  return svg
}

function toast(text, bad) {
  const el = h('div', { className: `toast ${bad ? 'bad' : ''}` }, text)
  $('toasts').append(el)
  setTimeout(() => el.remove(), 5000)
}

async function api(method, path, body) {
  const res = await fetch(path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body && JSON.stringify(body) })
  const data = await res.json().catch(() => ({}))
  if (res.status === 401) location.assign(`/auth/login?next=${encodeURIComponent(location.pathname + location.search)}`)
  if (!res.ok) throw Object.assign(new Error(data.error || 'RPCU Party did not answer. Try again.'), { status: res.status, link: data.link })
  return data
}
const attempt = f => async (...a) => { try { return await f(...a) } catch (e) { toast(e.message, true) } }

function theme() {
  const dark = () => (document.documentElement.dataset.theme ?? (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark')) === 'dark'
  const draw = () => $('theme').replaceChildren(icon(dark() ? 'sun' : 'moon'))
  $('theme').addEventListener('click', () => {
    localStorage.setItem('theme', document.documentElement.dataset.theme = dark() ? 'light' : 'dark')
    draw()
  })
  draw()
}

const clip = t => {
  t = Math.max(0, Math.floor(t || 0))
  const s = String(t % 60).padStart(2, '0'), m = Math.floor(t / 60) % 60, hrs = Math.floor(t / 3600)
  return hrs ? `${hrs}:${String(m).padStart(2, '0')}:${s}` : `${m}:${s}`
}
// swap replaces what a box shows and keeps the keyboard where it was.
function swap(box, ...nodes) {
  const all = () => [...box.querySelectorAll('button')]
  const name = b => b.getAttribute('aria-label') ?? b.textContent
  const before = all(), at = before.indexOf(document.activeElement)
  box.replaceChildren(...nodes)
  if (at < 0) return
  const after = all()
  ;(after.find(b => name(b) === name(before[at])) ?? after[Math.min(at, after.length - 1)])?.focus()
}
const art = m => h('img', { src: m.art, alt: '', className: m.kind === 'jellyfin' ? 'tall' : '', loading: 'lazy', onerror: e => { e.target.style.visibility = 'hidden' } })

// sure asks before something that can't be undone.
function sure(title, text, yes) {
  return new Promise(ok => {
    const box = h('dialog', { className: 'door', onclose: () => { box.remove(); ok(box.returnValue === 'yes') } },
      h('h2', {}, title), h('p', {}, text),
      h('button', { className: 'btn danger', type: 'button', onclick: () => box.close('yes') }, yes),
      h('button', { className: 'btn quiet', type: 'button', autofocus: true, onclick: () => box.close() }, 'Cancel'))
    document.body.append(box)
    box.showModal()
  })
}
// rename asks for a name; null when nothing should change.
function askName(now) {
  return new Promise(ok => {
    const input = h('input', { type: 'text', className: 'field', maxLength: 60, value: now, 'aria-label': 'Name of the party', autocomplete: 'off' })
    const box = h('dialog', { className: 'door', onclose: () => { box.remove(); ok(box.returnValue === 'yes' ? input.value : null) } },
      h('form', { onsubmit: e => { e.preventDefault(); box.close('yes') } }, h('h2', {}, 'Rename the party'), input,
        h('button', { className: 'btn primary', type: 'submit' }, 'Save'),
        h('button', { className: 'btn quiet', type: 'button', onclick: () => box.close() }, 'Cancel')))
    document.body.append(box)
    box.showModal()
    input.select()
  })
}

// when says a time in words, in the time zone of who reads it.
const when = ms => new Date(ms).toLocaleString([], { weekday: 'long', day: 'numeric', month: 'long', hour: '2-digit', minute: '2-digit' })
const soon = ms => {
  const min = Math.ceil((ms - Date.now()) / 60000)
  return min <= 1 ? 'in a moment' : min < 90 ? `in ${min} minutes` : min < 2880 ? `in ${Math.round(min / 60)} hours` : `in ${Math.round(min / 1440)} days`
}
// timeField is a box for a time ahead. The browser reads and shows it in local time.
const timeField = (label, ms) => {
  const local = t => new Date(t - new Date(t).getTimezoneOffset() * 60000).toISOString().slice(0, 16)
  return h('input', { type: 'datetime-local', className: 'field', 'aria-label': label, min: local(Date.now()), value: ms ? local(ms) : '' })
}
const timeOf = input => (input.value ? new Date(input.value).getTime() : 0)

// askTime returns a time, or null.
function askTime(now) {
  return new Promise(ok => {
    const input = timeField('When it starts', now)
    input.required = true
    const box = h('dialog', { className: 'door', onclose: () => { box.remove(); ok(box.returnValue === 'yes' ? timeOf(input) : null) } },
      h('form', { onsubmit: e => { e.preventDefault(); box.close('yes') } }, h('h2', {}, 'When does it start?'), input,
        h('button', { className: 'btn primary', type: 'submit' }, 'Save'),
        h('button', { className: 'btn quiet', type: 'button', onclick: () => box.close() }, 'Cancel')))
    document.body.append(box)
    box.showModal()
  })
}
// reactions fly over what plays, for everyone.
const reactions = ['😂', '😱', '❤️', '👏', '😢', '🔥']
const reactionNames = { '😂': 'Laugh', '😱': 'Shock', '❤️': 'Love', '👏': 'Applause', '😢': 'Cry', '🔥': 'Fire' }

async function endParty(id, name) {
  if (!await sure(`End “${name}”?`, 'It stops for everyone, and its queue and invite link are gone.', 'End the party')) return false
  me = await api('DELETE', `/api/parties/${id}`)
  return true
}

// linkJellyfin asks for a code and waits until it was typed in Jellyfin.
async function linkJellyfin() {
  const box = h('div', { className: 'quick' }, h('p', {}, 'Asking Jellyfin for a code…'))
  const cancel = h('button', { className: 'btn quiet', type: 'button', onclick: () => dialog.close() }, 'Cancel')
  const dialog = h('dialog', { className: 'door', onclose: () => dialog.remove() }, h('h2', {}, 'Link your Jellyfin account'), box, cancel)
  document.body.append(dialog)
  dialog.showModal()
  try {
    const done = await quick(box, '/api/jellyfin', me.jellyfinUrl, {}, () => dialog.open)
    if (!done) return false
    me.linked = done.name
    dialog.close()
    toast(`Linked to ${done.name} in Jellyfin.`)
    return true
  } catch (e) {
    box.replaceChildren(h('p', { role: 'alert' }, e.message))
    cancel.textContent = 'Close'
    return false
  }
}

// noAccount says that nothing tells which Jellyfin account is yours, and what helps.
const noAccount = then => [
  h('p', { className: 'hint' }, "RPCU Party doesn't know your Jellyfin account yet. Sign in to Jellyfin with the account you use here, or link it with a code."),
  h('div', { className: 'choices' },
    h('button', { className: 'btn primary', type: 'button', onclick: attempt(async () => { if (await linkJellyfin()) then?.() }) }, 'Link my Jellyfin'),
    h('a', { className: 'btn', href: me.jellyfinUrl, target: '_blank', rel: 'noopener' }, 'Open Jellyfin in a tab')),
]

// finder is the one box to choose with: a YouTube link, or a film's name.
function finder(label, pick) {
  const found = h('div', { className: 'list', hidden: true })
  const input = h('input', {
    type: 'text', autocomplete: 'off', 'aria-label': 'What to play',
    placeholder: me.jellyfin ? 'YouTube or Jellyfin link, or a film or show' : 'YouTube or YouTube Music link',
  })
  const isLink = t => /^(https?:\/\/)?([a-z-]+\.)*(youtube\.com|youtu\.be|youtube-nocookie\.com)\//i.test(t.trim())
  const choose = async what => {
    await pick(what)
    clearTimeout(wait)
    last++ // an answer still on its way would open the list again
    input.value = ''
    found.hidden = true
  }
  let last = 0, wait
  const show = async query => {
    const turn = ++last
    try {
      const r = await api('GET', `/api/films?${new URLSearchParams(query)}`)
      if (turn !== last) return
      found.replaceChildren(...r.found.map(m => h('button', {
        type: 'button', className: 'row',
        onclick: attempt(() => (m.series ? show({ series: m.id }) : choose({ item: m.id }))),
      }, art(m), h('span', { className: 'txt' }, h('b', {}, m.title), h('small', {}, m.series ? 'Series: choose an episode' : [m.by, m.length ? clip(m.length) : ''].filter(Boolean).join(' · '))))))
      if (query.series && r.found.length > 1) {
        found.prepend(h('button', { type: 'button', className: 'row', onclick: attempt(() => choose({ item: query.series })) },
          h('span', { className: 'txt' }, h('b', {}, `All ${r.found.length} episodes`), h('small', {}, 'The first one, then the others in the queue'))))
      }
      if (!r.found.length) found.replaceChildren(h('p', { className: 'hint' }, 'Nothing in Jellyfin has this name.'))
    } catch (e) {
      if (turn !== last) return
      if (e.link) found.replaceChildren(...noAccount(() => show(query)))
      else found.replaceChildren(h('p', { className: 'hint' }, e.message))
    }
    found.hidden = false
  }
  input.addEventListener('input', () => {
    clearTimeout(wait)
    const t = input.value.trim()
    if (!me.jellyfin || t.length < 2 || isLink(t) || t.includes('://')) { last++; found.hidden = true; return }
    wait = setTimeout(() => show({ q: t }), 250)
  })
  const button = h('button', { className: 'btn primary', type: 'submit' }, label)
  return h('div', { className: 'find' }, h('form', {
    onsubmit: async e => {
      e.preventDefault()
      const t = input.value.trim()
      if (!isLink(t) && me.jellyfin && t && !t.includes('://')) return show({ q: t })
      button.disabled = true
      await attempt(async () => {
        try { await choose({ link: t }) } catch (err) {
          if (!err.link) throw err
          found.replaceChildren(...noAccount(() => { found.hidden = true }))
          found.hidden = false
        }
      })()
      button.disabled = false
    },
  }, input, button), found)
}

// watching offers to go on with what your own Jellyfin apps play now.
function watching(label, pick) {
  const box = h('div', { className: 'watching list', hidden: true })
  let known = ''
  const look = async () => {
    if (!me.jellyfin || document.hidden) return
    const { watching: apps } = await api('GET', '/api/watching').catch(() => ({ watching: [] }))
    const key = JSON.stringify(apps.map(a => [a.screen, a.media.id]))
    box.hidden = !apps.length
    if (key === known) return
    known = key
    swap(box, ...apps.map(a => h('div', { className: 'row' }, art(a.media),
      h('span', { className: 'txt' }, h('b', { title: a.media.title }, a.media.title), h('small', {}, `You're watching this on ${a.screen}`)),
      h('button', {
        className: 'btn primary', type: 'button', 'aria-label': `${label}: ${a.media.title}`,
        onclick: attempt(async e => { const b = e.currentTarget; b.disabled = true; try { await pick(a) } finally { b.disabled = false } }),
      }, label))))
  }
  return { box, look }
}

// ---------------------------------------------------------------- home

function home() {
  const name = h('input', { type: 'text', className: 'field', maxLength: 60, placeholder: `${me.name}'s party`, 'aria-label': 'Name of the party (optional)', autocomplete: 'off' })
  const tell = h('input', { type: 'checkbox', checked: localStorage.getItem('discord') === 'yes', onchange: e => localStorage.setItem('discord', e.target.checked ? 'yes' : 'no') })
  const everyone = h('input', { type: 'checkbox', checked: localStorage.getItem('open') === 'yes', onchange: e => localStorage.setItem('open', e.target.checked ? 'yes' : 'no') })
  const later = timeField('When it starts (optional)')
  const open = async what => {
    const announce = me.discord && tell.checked
    const r = await api('POST', '/api/parties', { ...(what.link === '' ? {} : what), name: name.value, announce, open: everyone.checked, starts: timeOf(later) })
    if (announce) sessionStorage.setItem('announced', r.announced ? 'yes' : 'no')
    sessionStorage.setItem('joined', r.id)
    location.assign(`/p/${r.id}`)
  }
  const mine = watching('Continue in a party', a => { sessionStorage.setItem('take', a.screen); return open({}) })
  mine.look()
  const lists = h('div', {})
  const row = p => h('div', { className: 'row' }, h('a', { className: 'open', href: `/p/${p.id}` },
    p.media && art(p.media),
    h('span', { className: 'txt' }, h('b', {}, p.name), h('small', {}, [p.invited && !p.here ? "You're invited" : '', p.starts ? when(p.starts) : '', p.media ? p.media.title : p.starts ? 'Nothing chosen yet' : 'Nothing playing yet', p.mine || p.here || p.starts ? '' : p.people.join(', ')].filter(Boolean).join(' · '))),
    p.starts ? h('span', { className: 'pill', title: p.coming.join(', ') }, `${p.coming.length} coming`) : p.people.length ? h('span', { className: 'pill good' }, `${p.people.length} here`) : h('span', { className: 'pill' }, 'Empty')),
  p.mine && h('button', { className: 'icon-btn delete', type: 'button', title: 'End this party', 'aria-label': `End ${p.name}`, onclick: attempt(async () => { if (await endParty(p.id, p.name)) home() }) }, icon('x')))
  let shown = ''
  const list = () => {
    const now = JSON.stringify([me.parties, me.open])
    if (now === shown) return
    shown = now
    lists.replaceChildren(
      ...(me.parties.length ? [h('h2', { className: 'section' }, 'Your parties'), h('div', { className: 'list' }, me.parties.map(row))] : []),
      ...(me.open.length ? [h('h2', { className: 'section' }, 'Open parties'), h('div', { className: 'list' }, me.open.map(row))] : []))
  }
  list()
  const past = h('div', {})
  const history = ({ history: all }) => past.replaceChildren(...(all.length ? [
    h('h2', { className: 'section' }, 'Watched together'),
    h('div', { className: 'list' }, all.slice(0, history.more ? 30 : 5).map(e => {
      const m = e.media.at(-1), more = e.media.length - 1
      return h('div', { className: 'row past' }, art(m),
        h('span', { className: 'txt' }, h('b', { title: e.media.map(x => x.title).join('\n') }, [m.by && m.kind === 'jellyfin' ? m.by : '', m.title].filter(Boolean).join(' · ')),
          h('small', {}, [`with ${e.with.join(', ')}`, new Date(e.last).toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short' }), more ? `and ${more} more` : ''].filter(Boolean).join(' · '))),
        h('button', {
          className: 'btn', type: 'button', title: `Starts a party and shows it to ${e.with.join(', ')}`, 'aria-label': `Continue ${m.title} together`,
          onclick: attempt(async ev => {
            const b = ev.currentTarget
            b.disabled = true
            try {
              const { id } = await api('POST', `/api/history/${e.id}/again`, {})
              sessionStorage.setItem('joined', id)
              location.assign(`/p/${id}`)
            } catch (err) { b.disabled = false; throw err }
          }),
        }, m.kind === 'jellyfin' ? 'Continue together' : 'Play again'),
        h('button', { className: 'icon-btn delete', type: 'button', title: 'Remove from my history', 'aria-label': `Remove ${m.title} from my history`, onclick: attempt(async () => history(await api('DELETE', `/api/history/${e.id}`))) }, icon('x')))
    })),
    all.length > 5 && !history.more && h('button', { className: 'btn quiet', type: 'button', onclick: () => { history.more = true; history({ history: all }) } }, `Show all ${all.length}`),
  ].filter(Boolean) : [h('h2', { className: 'section' }, 'Watched together'), h('p', { className: 'hint' }, 'What you watch with someone else in a party shows up here, so that you can continue it together.')]))
  api('GET', '/api/history').then(history, () => {})
  clearInterval(home.timer)
  home.timer = setInterval(async () => {
    mine.look()
    if (document.hidden) return
    const r = await api('GET', '/api/parties').catch(() => null)
    if (r) { Object.assign(me, r); list() }
  }, 10000)
  // Jellyfin's button sends here someone whose account we don't know yet.
  const film = me.jellyfin && new URLSearchParams(location.search).get('film')
  const sent = film && h('div', { className: 'sent' }, h('button', {
    className: 'btn primary', type: 'button',
    onclick: attempt(async () => {
      try { await open({ item: film }) } catch (e) {
        if (!e.link) throw e
        sent.replaceChildren(...noAccount(() => open({ item: film })))
      }
    }),
  }, 'Start with what you chose in Jellyfin'))
  main.replaceChildren(
    h('section', { className: 'start' },
      h('h1', {}, 'Watch or listen together'),
      h('p', {}, me.jellyfin
        ? 'Paste a YouTube link or search Jellyfin, then send the invite link to your friends. Everyone sees the same picture at the same time, each in the app they like.'
        : 'Paste a YouTube link, then send the invite link to your friends. Everyone hears and sees the same thing at the same time.'),
      h('div', { className: 'options' }, h('label', { className: 'named' }, 'Name', name),
        h('label', { className: 'named', title: 'Leave it empty to start now' }, 'Later', later),
        h('label', { className: 'check' }, everyone, 'Open to everyone signed in'),
        me.discord && h('label', { className: 'check' }, tell, 'Tell everyone on Discord')),
      sent,
      mine.box,
      finder('Start a party', open),
      h('p', { className: 'hint' }, 'You can also start without anything and choose together.')),
    lists, past,
    ...(me.linked ? [
      h('h2', { className: 'section' }, 'Jellyfin account'),
      h('div', { className: 'list' }, h('div', { className: 'row' },
        h('span', { className: 'txt' }, h('b', {}, me.linked), h('small', {}, 'Linked with a code')),
        h('button', { className: 'btn quiet', type: 'button', onclick: attempt(async () => { me = await api('DELETE', '/api/jellyfin'); home() }) }, 'Unlink'))),
    ] : []),
    ...(me.devices.length ? [
      h('h2', { className: 'section' }, 'Linked programs'),
      h('div', { className: 'list' }, me.devices.map(d => h('div', { className: 'row' },
        h('span', { className: 'txt' }, h('b', {}, d.name), h('small', {}, `Linked ${new Date(d.made).toLocaleDateString()}`)),
        h('button', { className: 'btn quiet', type: 'button', onclick: attempt(async () => { me = await api('DELETE', `/api/devices/${d.id}`); home() }) }, 'Unlink')))),
    ] : []))
}

// ---------------------------------------------------------------- linking a program

async function link() {
  const code = new URLSearchParams(location.search).get('code') ?? ''
  const say = (title, text, ...more) => main.replaceChildren(h('section', { className: 'idle' }, h('h2', {}, title), h('p', {}, text), ...more))
  try {
    const { name } = await api('GET', `/api/link/${encodeURIComponent(code)}`)
    say(`Link “${name}” to your account?`, 'It will join parties as you. Only accept if you just asked for this on your own computer.',
      h('button', {
        className: 'btn primary', type: 'button',
        onclick: attempt(async () => { await api('POST', `/api/link/${encodeURIComponent(code)}`, {}); say('Linked', `Go back to ${name}: it is ready.`) }),
      }, 'Link it'), h('a', { className: 'btn quiet', href: '/' }, 'No, cancel'))
  } catch (e) { say('This link does not work', e.message) }
}

// ---------------------------------------------------------------- party

class Party {
  member = crypto.randomUUID()
  seekHeld = false
  notes = new Map()

  constructor(id) {
    this.id = id
    this.clock = new Clock()
    this.here = localStorage.getItem('here') !== 'no' // play on this device
  }

  async run() {
    // One click before anything plays: browsers only allow sound after it.
    // The player is there before the click, or the click wouldn't count for it.
    this.layout()
    if (sessionStorage.getItem('joined') !== this.id) await this.door()
    sessionStorage.setItem('joined', this.id)
    this.clock.start()
    this.connect()
    addEventListener('pagehide', () => navigator.sendBeacon(`/api/parties/${this.id}/do`, new Blob([JSON.stringify({ do: 'leave', member: this.member })], { type: 'application/json' })))
    addEventListener('pageshow', e => { if (e.persisted) this.connect() })
    setInterval(() => this.time(), 250)
    // The server speaks every 15 s. A line that died without a word, as after
    // sleep or on another network, is never closed by the browser.
    setInterval(() => { if (!this.over && Date.now() - this.heard > 40000) { this.note('net', 'warn', 'Connection lost. Coming back…'); this.connect() } }, 2000)
  }

  door() {
    return new Promise(ok => {
      // Browsers close it on a second Escape, whatever the page says: that is "Not now".
      const door = h('dialog', { className: 'door', oncancel: e => e.preventDefault(), onclose: () => { if (!door.returnValue) location.assign('/') } },
        h('h2', {}, `${me.name}, you're invited`), h('p', {}, 'Your friends will see that you joined.'),
        h('button', { className: 'btn primary', type: 'button', autofocus: true, onclick: () => { door.close('join'); door.remove(); ok() } }, 'Join the party'),
        h('a', { className: 'btn quiet', href: '/' }, 'Not now'))
      document.body.append(door)
      door.showModal()
    })
  }

  connect() {
    this.events?.close()
    const q = new URLSearchParams({ member: this.member, plays: this.here ? 1 : 0, device: 'Browser' })
    const es = this.events = new EventSource(`/api/parties/${this.id}/events?${q}`)
    es.addEventListener('state', e => { this.note('net'); this.update(JSON.parse(e.data)) })
    es.addEventListener('over', () => this.end())
    this.heard = Date.now()
    for (const kind of ['state', 'films', 'beat']) es.addEventListener(kind, () => { this.heard = Date.now() })
    es.addEventListener('films', e => { const before = this.films?.mine?.status; this.films = JSON.parse(e.data); this.remember(); this.draw(); if (this.films.mine?.status !== before) this.tracks() })
    es.addEventListener('chat', e => this.chat.all(JSON.parse(e.data)))
    es.addEventListener('say', e => this.chat.add(JSON.parse(e.data)))
    es.addEventListener('unsay', e => this.chat.remove(JSON.parse(e.data).id))
    es.addEventListener('react', e => { const r = JSON.parse(e.data); this.fly(r.emoji, r.name); this.sounds.play(r.emoji) })
    es.onerror = async () => {
      if (this.over) return
      this.note('net', 'warn', 'Connection lost. Coming back…')
      if (es.readyState !== EventSource.CLOSED) return
      // The server refused: find out why, and try again unless it is final.
      const res = await fetch(`/api/parties/${this.id}/do`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }).catch(() => null)
      if (res?.status === 401) return location.reload()
      if (res?.status === 404) return this.end()
      setTimeout(() => this.connect(), 2000)
    }
  }

  // leave goes home. The Jellyfin app leaves too: it would play on.
  async leave() {
    if (this.s?.media?.kind === 'jellyfin') await this.send('screen', { screen: '' }).catch(() => {})
    location.assign('/')
  }

  end() {
    if (this.over) return
    this.over = true
    this.events?.close()
    if (this.big) this.full(false)
    this.player?.close()
    main.replaceChildren(h('section', { className: 'idle' }, h('h2', {}, 'This party is over'), h('p', {}, this.s ? 'Its host ended it.' : 'Its host ended it, the link is wrong, or nobody was there for two days.'), h('a', { className: 'btn primary', href: '/' }, 'Start a new one')))
  }

  send(what, more) { return api('POST', `/api/parties/${this.id}/do`, { do: what, member: this.member, ...more }) }
  async add(what) {
    const { found, added } = await this.send('add', what)
    if (found > 1) toast(added < found ? `The queue is full: ${added} of ${found} episodes added.` : `${added} episodes added.`)
  }
  // take goes on here with what one of your apps plays: the app comes along.
  async take(screen) {
    localStorage.setItem('screen', screen)
    await this.send('take', { screen })
    toast('Your app loads again and goes on from the same place.')
  }
  act(what, more) { return attempt(() => this.send(what, more))() }
  // Reports have to arrive: the others wait for them.
  async report(rev, ready, length) {
    for (let i = 0; i < 5 && rev === this.s.rev; i++) {
      try { return await this.send('ready', { rev, ready, length }) } catch { await new Promise(ok => setTimeout(ok, 400 * (i + 1))) }
    }
  }

  layout() {
    const u = this.ui = {
      title: h('h1'), trial: h('div', { className: 'trial' }), notes: h('div', { 'aria-live': 'polite' }), stage: h('div'), video: h('div', { className: 'screen', hidden: true }),
      play: h('button', { className: 'play', type: 'button', onclick: () => this.act(this.s.playing ? 'pause' : 'play') }),
      name: h('b'), by: h('small'), status: h('span', { className: 'pill' }),
      stop: h('button', { className: 'icon-btn stop', type: 'button', title: 'Stop for everyone', 'aria-label': 'Stop for everyone', onclick: () => this.act('stop') }, icon('stop')),
      next: h('button', { className: 'icon-btn', type: 'button', title: 'Next', 'aria-label': 'Next', onclick: () => this.act('next', { rev: this.s.rev }) }, icon('next')),
      back: h('button', { className: 'icon-btn jump', type: 'button', title: 'Back 10 seconds', 'aria-label': 'Back 10 seconds', onclick: () => this.jump(-10) }, icon('back'), h('small', {}, '10')),
      ahead: h('button', { className: 'icon-btn jump', type: 'button', title: 'Ahead 10 seconds', 'aria-label': 'Ahead 10 seconds', onclick: () => this.jump(10) }, icon('ahead'), h('small', {}, '10')),
      react: h('div', { className: 'react', role: 'group', 'aria-label': 'React' }, reactions.map(e => h('button', { type: 'button', title: reactionNames[e], 'aria-label': reactionNames[e], onclick: () => this.act('react', { name: e }) }, e))),
      fly: h('div', { className: 'fly', 'aria-hidden': 'true' }),
      chat: h('button', { className: 'btn', type: 'button', hidden: true, onclick: () => this.chat.show() }, icon('chat'), h('span', {}, 'Chat')),
      fix: h('button', { className: 'btn', type: 'button', hidden: true, title: 'Loads it again for you alone, where the party is', onclick: () => this.fix() }, 'Fix my player'),
      tracks: h('div', { className: 'tracks', hidden: true }),
      remote: h('button', { className: 'btn touch', type: 'button', hidden: true, onclick: () => this.remote() }, icon('phone'), 'Remote'),
      vol: h('input', { type: 'range', className: 'vol', min: 0, max: 100, 'aria-label': 'Your volume', value: localStorage.getItem('volume') ?? 80, oninput: e => this.player?.setVolume(Number(e.target.value)) }),
      full: h('button', { className: 'icon-btn', type: 'button', onclick: () => this.full(!this.big) }, icon('full')),
      at: h('span', { className: 'num' }, '0:00'), length: h('span', { className: 'num' }),
      seek: h('input', {
        type: 'range', min: 0, max: 1, step: 1, value: 0, 'aria-label': 'Position',
        oninput: e => { this.seekHeld = true; u.at.textContent = clip(e.target.value); u.seek.setAttribute('aria-valuetext', clip(e.target.value)) },
        onchange: e => { this.seekHeld = false; this.act('seek', { position: Number(e.target.value) }) },
      }),
      rename: h('button', {
        className: 'icon-btn', type: 'button', hidden: true, title: 'Rename the party', 'aria-label': 'Rename the party',
        onclick: async () => { const name = await askName(this.s.name); if (name !== null) this.act('rename', { name }) },
      }, icon('pen')),
      end: h('button', { className: 'btn quiet', type: 'button', hidden: true, onclick: attempt(async () => { if (await endParty(this.id, this.s.name)) location.assign('/') }) }, 'End party'),
      clear: h('button', { className: 'btn quiet', type: 'button', hidden: true, onclick: () => this.act('clear') }, 'Clear'),
      resume: h('button', { className: 'btn primary', type: 'button', hidden: true, onclick: () => this.act('next', { rev: this.s.rev }) }, 'Play what is up next'),
      plan: h('div', { className: 'plan', hidden: true }),
      mine: watching('Continue here', a => this.take(a.screen)),
      people: h('div', { className: 'list' }), queue: h('div', { className: 'list' }),
      shared: h('input', { type: 'checkbox', onchange: e => this.act('share', { on: e.target.checked }) }),
      open: h('input', { type: 'checkbox', onchange: e => this.act('open', { on: e.target.checked }) }),
      here: h('input', { type: 'checkbox', checked: this.here, onchange: e => this.playHere(e.target.checked) }),
    }
    u.bar = h('div', { className: 'bar' },
      h('div', { className: 'now' }, u.play, h('span', { className: 'txt' }, u.name, u.by), u.status, u.back, u.ahead, u.stop, u.next, u.vol, u.full),
      h('div', { className: 'seek' }, u.at, u.seek, u.length),
      h('div', { className: 'under' }, u.react, u.chat, u.fix, u.remote), u.tracks)
    this.sounds ??= new Sounds()
    this.chat = new Chat({
      h, icon, clip, me: me.id, host: () => this.s?.host === me.id, over: u.fly, sound: name => this.sounds.play(name),
      send: attempt((what, more) => this.send(what, more).then(() => true)),
      unread: n => { u.unread = n; u.chat.lastChild.textContent = n ? `Chat (${n})` : 'Chat'; u.chat.classList.toggle('primary', n > 0); this.name() },
      away: on => { u.chat.hidden = !on },
    })
    u.shareRow = h('label', { className: 'check' }, u.shared, 'Everyone can control')
    u.openRow = h('label', { className: 'check', title: 'Everyone signed in sees this party on the home page, with who is in it, and can join' }, u.open, 'Open to everyone signed in')
    u.hereRow = h('label', { className: 'check' }, u.here, 'Play on this device')
    u.soundRow = h('label', { className: 'check' }, h('input', { type: 'checkbox', checked: this.sounds.on, onchange: e => this.sounds.set(e.target.checked) }), 'Sounds for messages and reactions')
    main.replaceChildren(h('div', { className: 'party' },
      h('div', { className: 'party-head' }, h('div', { className: 'name' }, u.title, u.rename), h('button', { className: 'btn primary', type: 'button', onclick: () => this.invite() }, icon('link'), 'Copy invite link'),
        h('button', { className: 'btn quiet', type: 'button', onclick: () => this.leave() }, 'Leave'), u.end),
      h('div', {}, u.plan, u.notes, u.mine.box, u.frame = h('div', { className: 'stage', onmousemove: () => this.wake(), ontouchstart: () => this.wake() }, u.video, u.stage, u.fly, u.bar), h('div', { className: 'more' }, finder('Add', what => this.add(what)))),
      h('div', { className: 'side' },
        h('section', {}, h('h2', {}, 'People'), u.people, h('p', { className: 'hint' }, u.shareRow, u.openRow, u.hereRow, u.soundRow)),
        this.chat.box,
        h('section', {}, h('h2', {}, 'Up next', u.clear), u.queue))))
    this.chat.watch()
    const told = sessionStorage.getItem('announced')
    sessionStorage.removeItem('announced')
    if (told) toast(told === 'yes' ? 'The invite link is on Discord.' : "The invite couldn't be posted on Discord. Copy the link instead.", told !== 'yes')
    this.full(false)
    document.addEventListener('fullscreenchange', () => { if (!document.fullscreenElement && this.real) this.full(false) })
    addEventListener('keydown', e => {
      if (e.ctrlKey || e.metaKey || e.altKey || e.target.matches('input:not([type="range"]):not([type="checkbox"])')) return
      if (e.key === 'f' && this.shown === 'video') this.full(!this.big)
      else if (e.key === 'Escape' && this.big) this.full(false)
      else this.wake()
    })
    if (this.here) this.open()
    setInterval(() => this.mine(), 8000)
    setInterval(() => { if (!document.hidden && !this.over) this.tracks() }, 6000)
  }

  // Only a party that plays nothing can go on with yours.
  mine() {
    const { s, ui: { mine } } = this
    if (this.over || !s || s.media || !(s.shared || s.host === me.id)) mine.box.hidden = true
    else mine.look()
  }

  // full fills the screen with the video and the few controls YouTube's
  // own lack. A phone that has no
  // full screen for a page gets the whole page instead.
  full(on) {
    const { frame, full } = this.ui
    this.big = on
    frame.classList.toggle('full', on)
    full.replaceChildren(icon(on ? 'small' : 'full'))
    full.title = on ? 'Leave full screen (F)' : 'Full screen (F)'
    full.setAttribute('aria-label', on ? 'Leave full screen' : 'Full screen')
    if (on && frame.requestFullscreen) frame.requestFullscreen().then(() => { this.real = true }, () => {})
    else if (!on && document.fullscreenElement) document.exitFullscreen().catch(() => {})
    if (!on) this.real = false
    this.wake()
  }

  // The controls leave a while after the last move. Only then is YouTube's
  // frame closed to the mouse, or it would keep the next move for itself.
  wake() {
    const { frame } = this.ui
    clearTimeout(this.sleep)
    frame.classList.remove('asleep')
    if (this.big) this.sleep = setTimeout(() => { if (!this.seekHeld && this.s?.playing) frame.classList.add('asleep'); else this.wake() }, 3000)
  }

  open() {
    this.player = new Player(this.ui.video, this.clock, {
      ready: (rev, ready, length) => this.report(rev, ready, length),
      ended: rev => this.send('ended', { rev }).catch(() => {}),
      blocked: on => (on
        ? this.note('blocked', 'warn', 'Your browser is waiting for a click before it plays.', h('button', { className: 'btn', type: 'button', onclick: () => this.player?.retry() }, 'Play'))
        : this.note('blocked')),
      silent: on => (on
        ? this.note('silent', 'warn', 'Your browser keeps the sound off until you click.', h('button', { className: 'btn primary', type: 'button', onclick: () => this.player?.sound() }, 'Turn the sound on'))
        : this.note('silent')),
      broken: () => this.note('broken', 'bad', "YouTube doesn't let this video play here.", h('button', { className: 'btn', type: 'button', onclick: () => this.act('next', { rev: this.s.rev }) }, 'Skip it')),
      user: playing => this.byHand(playing ? 'play' : 'pause'),
      moved: t => this.byHand('seek', { position: t }),
    })
    window.partyPlayer = this.player
    this.player.open().catch(e => this.note('broken', 'bad', `${e.message}. A content blocker may stop it.`))
  }

  // byHand is something done on YouTube's own bar. Without the right to, the
  // player goes back to the others.
  byHand(what, more) {
    if (this.s.shared || this.s.host === me.id) return this.act(what, more)
    toast('Only the host controls this party.', true)
    this.player.prime(false)
  }

  // fly shows a reaction over what plays.
  fly(emoji, name) {
    const el = h('span', {}, h('i', {}, emoji), h('small', {}, name))
    el.style.left = `${8 + Math.random() * 76}%`
    el.addEventListener('animationend', () => el.remove())
    setTimeout(() => el.remove(), 5000)
    this.ui.fly.append(el)
    while (this.ui.fly.children.length > 25) this.ui.fly.children[1].remove() // the first has the messages
  }

  jump(by) { return this.act('seek', { position: Math.max(0, position(this.s, this.clock.now()) + by) }) }

  // fix starts the player over: the one on this page, or your Jellyfin app.
  async fix() {
    if (this.shown === 'video') { this.player?.reset(); toast('Your player loads again.'); return }
    this.ui.fix.disabled = true
    setTimeout(() => { this.ui.fix.disabled = false }, 15000)
    await attempt(async () => {
      const { now } = await this.send('fix')
      toast(now ? 'Your app closes the film and opens it again, where the party is.' : 'Your app opens the film again as soon as the party plays.')
    })()
  }

  // remote is the party in big buttons, for a phone in the dark.
  remote() {
    if (this.pad) return
    const big = (name, label, f) => h('button', { type: 'button', className: 'big jump', 'aria-label': label, title: label, onclick: f }, icon(name), h('small', {}, '10'))
    const pad = this.pad = {
      title: h('h2'), by: h('p'), at: h('p', { className: 'num' }), status: h('span', { className: 'pill' }),
      back: big('back', 'Back 10 seconds', () => this.jump(-10)), ahead: big('ahead', 'Ahead 10 seconds', () => this.jump(10)),
      play: h('button', { type: 'button', className: 'big main', onclick: () => this.act(this.s.playing ? 'pause' : 'play') }),
      next: h('button', { type: 'button', className: 'btn', onclick: () => this.act('next', { rev: this.s.rev }) }, icon('next'), 'Next'),
      tracks: h('div', { className: 'tracks', hidden: true }),
      fix: h('button', { type: 'button', className: 'btn', onclick: () => this.fix() }, 'Fix my player'),
    }
    const box = h('dialog', { className: 'remote', 'aria-label': 'Remote', onclose: () => { box.remove(); this.pad = null } },
      h('button', { type: 'button', className: 'icon-btn close', 'aria-label': 'Close the remote', onclick: () => box.close() }, icon('x')),
      pad.title, pad.by, pad.at, pad.status,
      h('div', { className: 'pads' }, pad.back, pad.play, pad.ahead),
      h('div', { className: 'react', role: 'group', 'aria-label': 'React' }, reactions.map(e => h('button', { type: 'button', 'aria-label': reactionNames[e], onclick: () => this.act('react', { name: e }) }, e))),
      pad.tracks, h('div', { className: 'choices' }, pad.next, pad.fix))
    document.body.append(box)
    box.showModal()
    pad.play.focus()
    this.tracks()
    this.draw()
  }

  // tracks are the audio and subtitles of your own app: nobody else's change.
  // They are under the player, and in the remote.
  async tracks() {
    const boxes = [this.ui.tracks, this.pad?.tracks].filter(Boolean)
    const mine = this.films?.mine?.status === 'joined' && this.s?.media?.kind === 'jellyfin'
    const t = mine ? await api('GET', `/api/parties/${this.id}/tracks`).catch(() => null) : {}
    if (!t) return
    const key = JSON.stringify(t)
    const pick = (label, kind, list, now) => h('label', { className: 'named' }, label, h('select', {
      className: 'field', onchange: e => { this.act('track', { key: kind, index: Number(e.target.value) }); e.target.blur() },
    }, list.map(x => h('option', { value: x.index, selected: x.index === now }, x.label))))
    for (const box of boxes) {
      if (box.dataset.key === key || box.contains(document.activeElement)) continue
      box.dataset.key = key
      const audio = t.audio?.length > 1, subtitles = t.subtitles?.length > 0
      box.hidden = !audio && !subtitles
      box.replaceChildren(...[
        audio && pick('Audio', 'audio', t.audio, t.audioNow),
        subtitles && pick('Subtitles', 'subtitles', [{ index: -1, label: 'Off' }, ...t.subtitles], t.subtitlesNow ?? -1),
        (audio || subtitles) && h('p', { className: 'hint' }, t.show ? 'Only in your own app, and kept for the next episodes.' : 'Only in your own app.'),
      ].filter(Boolean))
    }
  }

  async invite() {
    const url = `${me.url || location.origin}/p/${this.id}`
    if (navigator.share && matchMedia('(pointer: coarse)').matches) return navigator.share({ title: 'RPCU Party', url }).catch(() => {})
    try { await navigator.clipboard.writeText(url); toast('Invite link copied. Paste it to your friends.') } catch { prompt('Copy this link:', url) }
  }

  playHere(on) {
    this.here = on
    localStorage.setItem('here', on ? 'yes' : 'no')
    this.shown = undefined
    if (on) this.open()
    else { this.player.close(); this.player = null }
    this.connect()
  }

  // note shows one message of a kind, or takes it away.
  note(kind, tone, text, ...more) {
    if (!text) { if (this.notes.delete(kind)) this.ui.notes.replaceChildren(...this.notes.values()); return }
    if (this.notes.get(kind)?.dataset.text === text) return
    const el = h('div', { className: `message ${tone}` }, h('span', {}, text), ...more)
    el.dataset.text = text
    this.notes.set(kind, el)
    this.ui.notes.replaceChildren(...this.notes.values())
  }

  update(s) {
    const first = !this.s, before = this.s?.media
    this.s = s
    if (first || !before !== !s.media) {
      const screen = first && sessionStorage.getItem('take')
      sessionStorage.removeItem('take')
      if (screen && !s.media) attempt(() => this.take(screen))()
      else this.mine()
    }
    this.stage()
    if (this.shown === 'video') this.player?.update(s, s.members.find(x => x.id === this.member)?.state)
    this.draw()
  }

  // stage shows the right thing: the video, the film's card, or nothing yet.
  stage() {
    const m = this.s.media
    const kind = !m ? 'none' : m.kind === 'jellyfin' ? 'film' : this.here ? 'video' : 'remote'
    if (kind === this.shown) return
    this.shown = kind
    this.chat.video(kind === 'video')
    for (const n of ['blocked', 'silent', 'broken']) this.note(n)
    const u = this.ui
    u.video.hidden = kind !== 'video'
    u.stage.hidden = kind === 'video'
    u.full.hidden = kind !== 'video'
    if (kind !== 'video') { this.player?.park(); if (this.big) this.full(false) }
    if (kind === 'none') {
      u.stage.replaceChildren(h('div', { className: 'idle' }, h('h2', {}, 'Nothing playing yet'), h('p', {}, me.jellyfin ? 'Paste a YouTube link or search a film below.' : 'Paste a YouTube link below.'), u.resume))
    } else if (kind === 'remote') {
      u.stage.replaceChildren(h('div', { className: 'idle' }, h('h2', {}, 'Playing on your other device'), h('p', {}, 'This page is your remote control.')))
    }
  }

  // The app chosen last time is chosen again.
  remember() {
    const mine = this.films?.mine, last = localStorage.getItem('screen')
    if (last === '*') return localStorage.removeItem('screen') // of an older version
    if (!last || !mine || mine.want || mine.status !== 'none' || this.s?.media?.kind !== 'jellyfin' || this.asked === this.s.rev) return
    this.asked = this.s.rev
    this.act('screen', { screen: last })
  }

  screen(name) {
    if (name) localStorage.setItem('screen', name)
    else localStorage.removeItem('screen')
    this.asked = this.s.rev
    this.act('screen', { screen: name })
  }

  film() {
    const m = this.s.media, mine = this.films?.mine ?? { status: 'none', open: [], want: '' }
    const key = JSON.stringify([m.id, mine])
    if (this.filmKey === key && this.ui.stage.querySelector('.film')) return
    this.filmKey = key
    const text = {
      none: mine.open.length ? 'Choose where you watch. The film opens there by itself.' : 'Open Jellyfin on your TV, phone or computer: it shows up here.',
      waiting: `Open Jellyfin on ${mine.want}: it joins by itself.`,
      open: 'Joining…', joined: 'You are in. Play, pause and jump here or in your app, it is the same for everyone.',
      shut: 'You closed the film. Press play to open it again where you stopped.',
      left: 'You left from your app. Choose it again to come back.',
      denied: "Your Jellyfin account can't see this film, so your app can't join.",
    }[mine.status]
    const button = (name, label) => h('button', { className: 'btn', type: 'button', 'aria-pressed': mine.want === name ? 'true' : 'false', onclick: () => this.screen(mine.want === name ? '' : name) }, label)
    const names = new Set()
    const open = mine.open.filter(d => !names.has(d.name) && names.add(d.name))
    swap(this.ui.stage, h('div', { className: 'film' }, h('img', { src: m.art, alt: '' }), h('div', {},
      h('h2', {}, 'Where do you watch?'),
      mine.status === 'account' ? noAccount() : [
        h('p', { className: 'hint' }, text),
        h('div', { className: 'choices' },
          open.map(d => button(d.name, `${d.name} (${d.app})`)),
          mine.want && !names.has(mine.want) ? button(mine.want, mine.want) : null,
          h('a', { className: 'btn', href: me.jellyfinUrl, target: '_blank', rel: 'noopener' }, 'Open Jellyfin in a tab')),
        this.ui.trial,
      ])))
    this.trial()
  }

  // trial offers a test of the player before the film, and shows how it goes.
  trial(t = this.tested) {
    const box = this.ui.trial, name = this.films?.mine?.want, last = localStorage.getItem('screen')
    this.tested = t
    const running = t && !t.done
    const here = [...new Set((this.films?.mine?.open ?? []).map(d => d.name))], known = [name, t?.screen, last].find(n => here.includes(n))
    const screens = running || this.s.running ? [] : known ? [known] : here.slice(0, 4)
    if (!t && !screens.length) return box.replaceChildren()
    const labels = { open: 'Opens the film', pause: 'Pauses', resume: 'Goes on after a pause', jump: 'Jumps to another place' }
    const states = { waiting: ['', 'Next'], running: ['warn', 'Testing'], good: ['good', 'Works'], bad: ['bad', "Didn't work"], skipped: ['', 'Skipped'] }
    const bad = t?.steps.filter(x => x.state === 'bad').map(x => x.name) ?? [], apart = Math.abs(t?.apart ?? 0)
    const said = !t ? 'Plays the film for about half a minute on your device. Nobody else notices, and your place in the film is kept.'
      : running ? `Testing ${t.screen}. Leave the film alone, it closes by itself.`
        : t.stopped === 'party' ? 'The party started, so the test ended early.'
          : t.stopped === 'app' ? 'The film was closed in the app, so the test ended.'
            : t.stopped === 'off' ? "Jellyfin didn't answer. Try again."
              : bad.includes('open') ? `The film didn't start on ${t.screen}. Close the app there, open it again and test once more.`
                : bad.length ? `It plays, but had trouble. The party helps an app that gets stuck; another app may do better.`
                  : apart <= 0.5 ? `Ready. ${t.screen} stays within half a second of the party.`
                    : `Ready. ${t.screen} is about ${apart} s ${t.apart > 0 ? 'ahead' : 'behind'}: only noticeable in the same room.`
    box.replaceChildren(...[
      t && h('ul', { className: 'steps' }, t.steps.map(x => h('li', {}, labels[x.name], h('span', { className: `pill ${states[x.state][0]}` }, states[x.state][1])))),
      h('p', { className: 'hint', role: 'status' }, said),
      screens.length && h('div', { className: 'choices' }, screens.map(n => h('button', { className: 'btn', type: 'button', onclick: () => this.test(n) }, t?.screen === n ? 'Test again' : `Test ${n}`))),
    ].filter(Boolean))
  }

  test = attempt(async screen => {
    await this.send('test', { screen })
    clearInterval(this.testing)
    const look = async () => {
      const t = await api('GET', '/api/test').catch(() => null)
      if (!t || this.over) return
      if (t.done) clearInterval(this.testing)
      this.trial(t)
    }
    this.testing = setInterval(look, 1000)
    look()
  })

  // name is what the browser's tab says.
  name() {
    const { s, ui: { unread } } = this
    if (s) document.title = `${unread ? `(${unread}) ` : ''}${s.media?.title ?? s.name} · RPCU Party`
  }

  draw() {
    const { s, ui: u } = this
    if (!s) return
    const m = s.media, film = m?.kind === 'jellyfin'
    const mayControl = s.shared || s.host === me.id
    this.name()
    this.chat.draw()
    u.title.textContent = s.name
    u.bar.hidden = !m
    u.end.hidden = u.rename.hidden = s.host !== me.id
    u.clear.hidden = s.queue.length < 2 || !mayControl
    u.resume.hidden = !s.queue.length || !mayControl
    if (film) { this.film(); this.remember() }
    u.vol.hidden = film || !this.here
    u.hereRow.hidden = film
    u.shared.checked = s.shared
    u.shared.disabled = u.open.disabled = s.host !== me.id
    u.open.checked = s.open
    if (m) {
      u.name.textContent = m.title
      u.by.textContent = m.by ?? ''
      u.play.replaceChildren(icon(s.playing ? 'pause' : 'play'))
      u.play.setAttribute('aria-label', s.playing ? 'Pause for everyone' : 'Play for everyone')
      u.play.disabled = u.stop.disabled = u.next.disabled = u.seek.disabled = !mayControl
      if (s.starts) u.play.disabled = s.host !== me.id
      u.seek.max = m.length || 1
      u.length.textContent = m.length ? clip(m.length) : ''
      u.seek.disabled ||= !m.length
    }
    const mine = this.films?.mine?.status === 'joined'
    u.fix.hidden = !m || (film ? !mine : !this.here)
    u.remote.hidden = !m
    u.back.disabled = u.ahead.disabled = !mayControl || !m?.length
    this.people(film)
    const seats = this.films?.seats ?? [], slow = seats.filter(x => x.status === 'joined' && ['stuck', 'helping', 'loading'].includes(x.health))
    const waitingFor = film
      ? (slow.length ? slow : seats.filter(x => !['joined', 'left', 'shut', 'denied'].includes(x.status))).map(x => (x.user === me.id ? 'you' : x.name))
      : s.members.filter(x => x.state === 'loading').map(x => (x.user === me.id ? 'you' : x.name))
    const late = s.playing && !s.running && waitingFor.length
    u.status.hidden = !m || (!late && s.playing && s.running)
    u.status.className = `pill ${late ? 'warn' : ''}`
    u.status.textContent = late ? `Waiting for ${[...new Set(waitingFor)].join(', ')}` : s.playing ? (s.position > 1 ? 'Waiting for an app to load' : 'Starting') : s.starts ? 'Planned' : 'Paused'
    // One slow person never blocks the others.
    const absent = film && !slow.length && seats.some(x => !['joined', 'left', 'shut', 'denied'].includes(x.status))
    if (absent && late && mayControl) this.note('late', 'warn', 'Some people have no app ready. They can join in the middle.', h('button', { className: 'btn', type: 'button', onclick: () => this.act('play') }, 'Start now'))
    else this.note('late')
    if (m && !s.starts && !s.playing && s.position < 1 && new Set(s.members.map(x => x.user)).size === 1) this.note('alone', 'good', 'Loaded. Send the invite link to your friends, then press play when everyone is here.')
    else this.note('alone')
    // Jellyfin converts the film for this app more slowly than it plays: it will keep stopping.
    const crawl = film && seats.find(x => x.user === me.id && x.status === 'joined' && x.slow)
    if (crawl) this.note('slow', 'warn', `Jellyfin can't convert this film fast enough for ${crawl.device || 'your player'}, so it will keep stopping. Watch it in an app that plays the file as it is: Jellyfin Media Player on a computer, or Jellyfin on your TV.`, h('a', { className: 'btn', href: 'https://jellyfin.org/downloads/clients/', target: '_blank', rel: 'noopener' }, 'Get an app'))
    else this.note('slow')
    this.browsers(film, seats)

    if (this.pad) {
      const { pad } = this
      if (!m) pad.title.closest('dialog').close()
      else {
        pad.title.textContent = m.title
        pad.by.textContent = m.by ?? ''
        pad.play.replaceChildren(icon(s.playing ? 'pause' : 'play'))
        pad.play.setAttribute('aria-label', s.playing ? 'Pause for everyone' : 'Play for everyone')
        pad.play.disabled = u.play.disabled
        pad.next.disabled = u.next.disabled
        pad.back.disabled = pad.ahead.disabled = u.back.disabled
        pad.fix.hidden = u.fix.hidden
        pad.status.hidden = u.status.hidden
        pad.status.className = u.status.className
        pad.status.textContent = u.status.textContent
      }
    }
    this.queue(mayControl)
    this.time()
  }

  // plan says when a planned party starts and who comes.
  plan() {
    const { s, ui: { plan } } = this, host = s.host === me.id, going = s.going ?? []
    const key = s.starts ? JSON.stringify([s.starts, soon(s.starts), going, host]) : ''
    if (key === this.planKey) return
    this.planKey = key
    plan.hidden = !key
    if (!key) return
    const mine = going.some(g => g.user === me.id)
    swap(plan,
      h('div', { className: 'txt' }, h('b', {}, `Starts ${soon(s.starts)}`), h('span', {}, when(s.starts)),
        h('small', {}, going.length ? `Coming: ${going.map(g => (g.user === me.id ? 'you' : g.name)).join(', ')}` : 'Nobody said they come yet.')),
      h('button', { className: mine ? 'btn' : 'btn primary', type: 'button', 'aria-pressed': mine ? 'true' : 'false', onclick: () => this.act('coming', { on: !mine }) }, mine ? "I can't come" : "I'm coming"),
      ...(host ? [h('button', { className: 'btn', type: 'button', onclick: async () => { const at = await askTime(this.s.starts); if (at) this.act('plan', { starts: at }) } }, 'Change the time'),
        h('button', { className: 'btn', type: 'button', onclick: () => this.act('plan', {}) }, 'Start now')] : []))
  }

  // queue is drawn again only when it changed: a click on it isn't lost.
  queue(mayControl) {
    const { s, ui: u } = this, names = new Map(s.members.map(x => [x.user, x.user === me.id ? 'you' : x.name]))
    const wanted = e => { const known = (e.votes ?? []).map(v => names.get(v)).filter(Boolean); return known.length ? ` · wanted by ${known.join(', ')}` : '' }
    const key = JSON.stringify([s.queue, mayControl, [...names]])
    if (key === this.queueKey) return
    this.queueKey = key
    swap(u.queue, ...s.queue.map(e => h('div', { className: 'row queued' }, art(e),
      h('span', { className: 'txt' }, h('b', { title: e.title }, e.title), h('small', {}, `${e.auto ? 'Next episode' : `Added by ${e.addedBy}`}${wanted(e)}`)),
      h('button', { className: 'icon-btn vote', type: 'button', title: e.votes?.includes(me.id) ? 'Take your vote back' : 'Vote to play this sooner', 'aria-label': `Vote for ${e.title}, ${e.votes?.length ?? 0} now`, 'aria-pressed': e.votes?.includes(me.id) ? 'true' : 'false', onclick: () => this.act('vote', { key: e.key }) }, icon('up'), String(e.votes?.length ?? 0)),
      mayControl && h('button', { className: 'icon-btn delete', type: 'button', title: 'Remove', 'aria-label': `Remove ${e.title}`, onclick: () => this.act('remove', { key: e.key }) }, icon('x')))))
    u.queue.append(h('p', { className: 'hint' }, s.queue.length ? 'Vote for what you want: the most wanted plays next.' : 'Everyone can add something below the player, and vote for what plays next.'))
  }

  // browsers tells, before the film plays, whose browser would have it converted:
  // this page checks its own browser, for whoever watches in a Jellyfin tab here
  // or hasn't chosen yet, and tells the party.
  browsers(film, seats) {
    const mine = this.films?.mine, m = this.s.media
    const app = mine?.want && mine.open.find(d => d.name === mine.want)?.app
    const why = film && mine && (!mine.want || app === 'Jellyfin Web') ? here(m.videos) : ''
    const key = film ? `${m.id} ${why}` : ''
    if (film && this.browserKey !== key) {
      this.browserKey = key
      this.send('browser', { text: why }).catch(() => { this.browserKey = '' })
    }
    const playing = this.s.playing && this.s.running
    const get = h('a', { className: 'btn', href: 'https://jellyfin.org/downloads/clients/', target: '_blank', rel: 'noopener' }, 'Get an app')
    // What the chosen app said it plays, by Jellyfin's own choice, comes first.
    const own = film && seats.find(x => x.user === me.id && x.converts && !['left', 'shut', 'denied'].includes(x.status))
    if (own && !playing) {
      const capped = /quality setting/.test(own.converts)
      this.note('browser', 'warn', `Jellyfin would convert this film for ${own.device || mine?.want || 'your app'}, because of ${own.converts}, and the party may keep waiting for you. ${capped ? 'Set its streaming quality to the highest in its settings, or watch' : 'Watch'} it in another app${capped ? '' : ', like Jellyfin Media Player or Jellyfin on your TV'}.`, capped ? null : get)
    } else if (why && !playing) this.note('browser', 'warn', `This browser can't play this film's ${why} as it is. In a Jellyfin tab here, Jellyfin would convert it while it plays, and the party would keep waiting for you. Watch it on your TV or in Jellyfin Media Player instead.`, get)
    else this.note('browser')
    const others = [...new Set(seats.filter(x => (x.converts || x.browser) && x.user !== me.id && !['left', 'shut', 'denied'].includes(x.status)).map(x => x.name))]
    if (film && others.length && !playing) this.note('browsers', 'warn', `Jellyfin would convert this film for ${others.join(', ')}: their app or browser can't play it as it is, and the party may keep waiting.`)
    else this.note('browsers')
  }

  people(film) {
    const labels = {
      ready: ['good', 'In sync'], loading: ['warn', 'Loading'], behind: ['warn', 'Catching up'], watching: ['', 'Here'],
      joined: ['good', 'In sync'], open: ['warn', 'Joining'], waiting: ['warn', 'Opening the app'], none: ['warn', 'Choosing'], account: ['bad', 'No Jellyfin yet'], shut: ['', 'Closed the film'], left: ['', 'Left'], denied: ['bad', "Can't see it"],
    }
    const health = x => {
      const by = Math.abs(x.behind ?? 0)
      return { late: ['warn', x.behind < 0 ? `${by} s ahead` : `${by} s behind`], loading: ['warn', 'Loading'], stuck: ['bad', 'Stuck'], helping: ['warn', 'Opening again'] }[x.health]
    }
    const order = ['ready', 'behind', 'loading', 'watching']
    const all = new Map()
    for (const x of this.s.members) {
      const old = all.get(x.user)
      if (!old || order.indexOf(x.state) < order.indexOf(old.state)) all.set(x.user, x)
    }
    if (film) for (const x of this.films?.seats ?? []) all.set(x.user, { ...x, state: x.status })
    this.ui.people.replaceChildren(...[...all.values()].map(x => {
      const [tone, text] = this.s.media ? (x.state === 'joined' && x.slow && ['warn', 'Too slow to convert']) || ((x.converts || x.browser) && !(this.s.playing && this.s.running) && ['warn', 'Would convert']) || (x.state === 'joined' && health(x)) || labels[x.state] || ['', ''] : ['good', 'Here']
      const where = x.device && x.device !== 'Browser' ? x.device : ''
      return h('div', { className: 'row' }, h('span', { className: 'txt' }, h('b', {}, x.name + (x.user === me.id ? ' (you)' : '')), h('small', {}, [x.user === this.s.host ? 'Host' : '', where].filter(Boolean).join(' · '))), h('span', { className: `pill ${tone}` }, text))
    }))
  }

  time() {
    if (this.s) this.plan()
    if (!this.s?.media || this.seekHeld) return
    const p = position(this.s, this.clock.now())
    this.ui.at.textContent = clip(p)
    if (this.pad) this.pad.at.textContent = this.s.media.length ? `${clip(p)} / ${clip(this.s.media.length)}` : clip(p)
    this.ui.seek.value = p
    this.ui.seek.setAttribute('aria-valuetext', clip(p))
  }
}

// ---------------------------------------------------------------- start

let me
theme()
try {
  me = await api('GET', '/api/me')
  $('who').textContent = me.name
  $('demo').hidden = !me.demo
  const party = location.pathname.match(/^\/p\/([^/]+)$/)
  if (party) await new Party(party[1]).run()
  else if (location.pathname === '/link') await link()
  else home()
} catch (e) {
  main.replaceChildren(h('section', { className: 'idle' }, h('h2', {}, 'RPCU Party did not open'), h('p', {}, e.message), h('button', { className: 'btn', type: 'button', onclick: () => location.reload() }, 'Try again')))
}
