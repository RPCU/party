// "Watch together" on the page of a film, an episode, a season or a show, and a
// banner on the home page while a party is on. Also says when Jellyfin restarted
// under an open page, which then misses things until it is loaded again.
(() => {
  const { src, dataset: { boot } } = document.currentScript
  const kinds = ['Movie', 'Episode', 'Season', 'Series']

  const el = (tag, props = {}, ...children) => {
    const e = document.createElement(tag)
    for (const [k, v] of Object.entries(props)) k in e ? (e[k] = v) : e.setAttribute(k, v)
    e.append(...children.filter(Boolean))
    return e
  }

  const ask = async (what, wish = {}) => {
    const res = await fetch(ApiClient.getUrl(`PartyBridge/Me/${what}`), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `MediaBrowser Token="${ApiClient.accessToken()}"` },
      body: JSON.stringify(wish),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw Object.assign(new Error(data.error || "RPCU Party didn't answer. Try again."), { url: data.url })
    return data
  }

  const style = () => document.getElementById('party-style') || document.head.append(el('style', { id: 'party-style', textContent: `
    .party-box { width: min(440px, calc(100vw - 32px)); box-sizing: border-box; padding: 24px; border: 1px solid rgb(255 255 255 / .12); border-radius: 16px;
      background: #18213a; color: #eef2fb; font: inherit; }
    .party-box::backdrop { background: rgb(0 0 0 / .6); }
    .party-box h2 { margin: 0 0 4px; font-size: 1.3em; font-weight: 600; }
    .party-box h3 { margin: 18px 0 6px; font-size: .9em; font-weight: 600; opacity: .8; }
    .party-box p { margin: 6px 0; opacity: .8; }
    .party-box label { display: flex; gap: 8px; align-items: center; margin: 12px 0; cursor: pointer; }
    .party-box button, .party-box a.party-go { display: block; box-sizing: border-box; width: 100%; margin: 8px 0 0; padding: 11px 16px; border: 1px solid rgb(255 255 255 / .16); border-radius: 12px;
      background: rgb(255 255 255 / .06); color: inherit; font: inherit; text-align: center; text-decoration: none; cursor: pointer; }
    .party-box button:hover, .party-box button:focus-visible, .party-box a.party-go:hover { border-color: #42b0e5; outline: none; }
    .party-box .party-main { background: #42b0e5; border-color: #42b0e5; color: #071225; font-weight: 600; }
    .party-box .party-row { display: grid; grid-template-columns: 1fr auto auto; gap: 8px; align-items: center; margin-top: 8px; }
    .party-box .party-row button { width: auto; margin: 0; padding: 8px 12px; }
    .party-box .party-row small { display: block; opacity: .7; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .party-box .party-row div { min-width: 0; }
    .party-box button:disabled { opacity: .5; }
    .party-box input[type="datetime-local"] { flex: 1; min-width: 0; padding: 8px 10px; border: 1px solid rgb(255 255 255 / .16); border-radius: 10px; background: rgb(255 255 255 / .06); color: inherit; font: inherit; color-scheme: dark; }
    .rpcu-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; margin: 0 0 1.2em; }
    .rpcu-actions:empty { display: none; }
    .layout-mobile .rpcu-actions { justify-content: center; margin-top: .6em; }
    .rpcu-action { display: inline-flex; align-items: center; gap: 8px; margin: 0; padding: 9px 16px; border: 1px solid rgb(255 255 255 / .18); border-radius: 999px; background: rgb(255 255 255 / .08); color: inherit; font: inherit; font-weight: 500; cursor: pointer; }
    .rpcu-action:hover, .rpcu-action:focus-visible { border-color: #42b0e5; background: rgb(66 176 229 / .2); outline: none; }
    .rpcu-action .material-icons { font-size: 1.3em; }
    .rpcu-convert { display: flex; gap: 10px; align-items: flex-start; max-width: 46em; margin: 0 0 1.2em; padding: 10px 14px; border: 1px solid rgb(240 180 60 / .5); border-radius: 12px; background: rgb(240 180 60 / .1); line-height: 1.4; }
    .rpcu-convert .material-icons { color: #f0b43c; font-size: 1.3em; }
    .rpcu-convert a { color: #42b0e5; }
    .party-banner { position: fixed; z-index: 900; left: 50%; bottom: calc(20px + env(safe-area-inset-bottom)); transform: translateX(-50%); display: flex; align-items: center; gap: 12px;
      width: max-content; max-width: calc(100vw - 32px); box-sizing: border-box; padding: 10px 10px 10px 18px; border: 1px solid #42b0e5; border-radius: 14px; background: #18213a; color: #eef2fb; box-shadow: 0 8px 30px rgb(0 0 0 / .5); }
    .party-banner div { min-width: 0; }
    .party-banner b, .party-banner small { display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .party-banner small { opacity: .75; }
    .party-banner button { flex: none; padding: 9px 16px; border: 0; border-radius: 10px; background: #42b0e5; color: #071225; font: inherit; font-weight: 600; cursor: pointer; }
    .party-banner button:last-child { padding: 9px 12px; background: none; color: inherit; }
    .party-banner button:disabled { opacity: .5; }` }))

  // converts tells why this browser can't play a version's video as it is, as
  // Jellyfin's web player decides it (its device profile): Jellyfin then converts
  // it while it plays, which a big film can be too slow for. Nothing when it can.
  // can(type) is canPlayType; hdr is whether the web player sends HDR there.
  // BEGIN converts
  const converts = (streams, can, hdr) => {
    const v = streams.find(m => m.Type === 'Video')
    if (!v) return ''
    const codec = (v.Codec || '').toLowerCase(), profile = (v.Profile || '').toLowerCase(), deep = (v.BitDepth || 8) > 8 || /10/.test(profile)
    const range = v.VideoRangeType || 'SDR'
    const ok = t => !!can(`video/mp4; codecs="${t}"`).replace(/no/, '')
    const fine = {
      h264: !deep,
      hevc: (ok('hvc1.1.L120') || ok('hev1.1.L120') || ok('hvc1.1.0.L120') || ok('hev1.1.0.L120')) && (!deep || ok('hvc1.2.4.L123') || ok('hev1.2.4.L123')),
      av1: ok('av01.0.15M.08') && ok('av01.0.15M.10'),
      vp9: !!can('video/webm; codecs="vp9"').replace(/no/, ''),
    }[codec]
    if (!fine) return { h264: 'its 10-bit H.264 video', hevc: `its ${deep ? '10-bit ' : ''}HEVC video`, av1: 'its AV1 video', vp9: 'its VP9 video' }[codec] || `its ${{ mpeg2video: 'MPEG-2', mpeg4: 'MPEG-4', msmpeg4v3: 'DivX', vc1: 'VC-1', wmv3: 'WMV' }[codec] || codec.toUpperCase() || 'video'} video`
    // Dolby Vision plays from its HDR10 or SDR layer, when it has one.
    if (/^DOVI$|DOVIInvalid|DOVIWithEL$/.test(range)) return 'its Dolby Vision video'
    if (/HDR10|HLG/.test(range) && !hdr) return 'its HDR video'
    return ''
  }
  // END converts
  // Whether the web player sends HDR to this browser, as Jellyfin's web player decides it.
  const hdr = (ua => {
    const mac = /Macintosh/.test(ua), mobile = /Mobi|Android|iPhone|iPad|iPod/.test(ua)
    const v = re => +(ua.match(re)?.[1] || 0)
    if (/Edg\//.test(ua)) return v(/Edg\/(\d+)/) >= 121
    if (/Firefox\//.test(ua)) return mac && v(/Firefox\/(\d+)/) >= 100
    if (/Chrome\//.test(ua)) return !mobile
    return /Safari\//.test(ua) && (mac || /iPhone|iPad|iPod/.test(ua))
  })(navigator.userAgent)

  // warning says when this browser would have the film converted while it plays.
  const warning = item => {
    const sources = (item.MediaSources || []).filter(m => m.MediaStreams?.length)
    if (!sources.length || !['Movie', 'Episode'].includes(item.Type)) return null
    const video = document.createElement('video'), can = t => video.canPlayType(t)
    const why = sources.map(m => converts(m.MediaStreams, can, hdr))
    if (why.some(w => !w)) return null // one version plays as it is
    return el('p', { className: 'rpcu-convert', role: 'note' },
      el('span', { className: 'material-icons warning', 'aria-hidden': 'true' }),
      el('span', { textContent: `This browser can't play ${why[0]} as it is, so Jellyfin converts it while it plays, and it may keep stopping. For this one, use Jellyfin Media Player or the Jellyfin app on your TV. ` },
        el('a', { href: 'https://jellyfin.org/downloads/clients/', target: '_blank', rel: 'noopener', textContent: 'Get an app' })))
  }

  // when says a time in words, in the time zone of who reads it.
  const when = ms => new Date(ms).toLocaleString([], { weekday: 'long', day: 'numeric', month: 'long', hour: '2-digit', minute: '2-digit' })

  async function dialog(item) {
    style()
    const body = el('div', {}, el('p', { textContent: 'Looking for parties…' }))
    const box = el('dialog', { className: 'party-box', onclose: () => box.remove() },
      el('h2', { textContent: 'Watch together' }), body, el('button', { type: 'button', textContent: 'Close', onclick: () => box.close() }))
    box.addEventListener('click', e => { if (e.target === box) box.close() })
    // Jellyfin's own keys would move the page behind.
    box.addEventListener('keydown', e => e.stopPropagation())
    document.body.append(box)
    box.showModal()

    const say = (text, ...more) => body.replaceChildren(el('p', { textContent: text, role: 'status' }), ...more)
    const failed = e => say(e.message, e.url && el('a', { className: 'party-go party-main', href: e.url, target: '_blank', rel: 'noopener', textContent: 'Open RPCU Party' }))
    const invited = r => {
      const copy = el('button', { type: 'button', className: 'party-main', textContent: 'Copy the invite link', onclick: async () => {
        try { await navigator.clipboard.writeText(r.url); copy.textContent = 'Copied' } catch { prompt('Invite link', r.url) }
      } })
      return [copy, el('a', { className: 'party-go', href: r.url, target: '_blank', rel: 'noopener', textContent: 'Open the party' })]
    }
    const run = f => async e => {
      for (const b of body.querySelectorAll('button')) b.disabled = true
      try { await f(e) } catch (err) { failed(err) }
    }

    try {
      const { parties, open, discord } = await ask('list', { item: item.Id })
      const everyone = el('input', { type: 'checkbox' }), tell = el('input', { type: 'checkbox' })
      const now = Date.now()
      const later = el('input', { type: 'datetime-local', min: new Date(now - new Date(now).getTimezoneOffset() * 60000).toISOString().slice(0, 16), oninput: () => { go.textContent = later.value ? 'Plan the party' : 'Start a party' } })
      const go = el('button', { type: 'button', className: 'party-main', textContent: 'Start a party', onclick: run(async () => {
        const r = await ask('start', { item: item.Id, open: everyone.checked, announce: tell.checked, starts: later.value ? new Date(later.value).getTime() : 0 })
        const told = r.announced === false ? " The invite couldn't be posted on Discord." : r.announced ? ' The invite is on Discord.' : ''
        say((r.starts ? `Planned for ${when(r.starts)}. Send the link to your friends: they can say if they come.` : 'Your party starts here in a moment. Send the link to your friends: they can join at any time.') + told, ...invited(r))
      }) })
      const row = p => el('div', { className: 'party-row' },
        el('div', {}, p.name, el('small', { textContent: [p.starts ? when(p.starts) : '', p.media?.title || 'Nothing playing', p.people.join(', ')].filter(Boolean).join(' · ') })),
        el('button', { type: 'button', textContent: 'Join', onclick: run(async () => { const r = await ask('join', { party: p.id }); say(r.starts ? `You're in “${r.name}”. It opens here by itself ${when(r.starts)}, if Jellyfin is open.` : `Joining “${r.name}”. It opens here by itself.`, ...invited(r)) }) }),
        el('button', { type: 'button', textContent: 'Add', title: `Add this to ${p.name}`, onclick: run(async () => { const r = await ask('add', { party: p.id, item: item.Id }); say(r.added > 1 ? `Added ${r.added} episodes to “${r.name}”.` : `Added to “${r.name}”.`, ...invited(r)) }) }))
      body.replaceChildren(...[
        el('label', {}, everyone, 'Everyone signed in to RPCU Party can see and join it'),
        discord && el('label', {}, tell, 'Tell everyone on Discord'),
        el('label', { title: 'Leave it empty to start now' }, 'Later', later),
        go,
        parties.length && el('h3', { textContent: 'Your parties' }), ...parties.map(row),
        open.length && el('h3', { textContent: 'Open parties' }), ...open.map(row),
      ].filter(Boolean))
    } catch (e) { failed(e) }
  }

  async function show(page) {
    const id = new URLSearchParams(location.hash.split('?')[1] || location.search).get('id')
    const under = page.querySelector('.detailPagePrimaryContent')
    if (!id || !under || !window.ApiClient) return
    page.querySelector('.btnParty')?.remove()
    page.querySelector('.rpcu-convert')?.remove()
    const item = await ApiClient.getItem(ApiClient.getCurrentUserId(), id)
    if (!kinds.includes(item.Type) || item.LocationType === 'Virtual' || page.querySelector('.btnParty')) return
    style()
    // Shared with Jellysweep's button.
    const row = page.querySelector('.rpcu-actions') || el('div', { className: 'rpcu-actions focuscontainer-x' })
    if (!row.isConnected) under.prepend(row)
    const note = warning(item)
    if (note) row.after(note)
    row.prepend(el('button', { type: 'button', className: 'btnParty rpcu-action emby-button', onclick: () => dialog(item) },
      el('span', { className: 'material-icons groups', 'aria-hidden': 'true' }), 'Watch together'))
  }

  // The banner: a party that is on, or starts within a quarter of an hour.
  const closed = new Set(JSON.parse(sessionStorage.getItem('party-closed') || '[]'))
  let banner, timer, restarted = false
  const atHome = () => /^#!?\/?home/.test(location.hash)
  const clear = () => { banner?.remove(); banner = undefined }
  async function look() {
    if (restarted) return
    if (!atHome()) { clearInterval(timer); timer = undefined; return clear() }
    if (document.hidden || !window.ApiClient?.accessToken()) return
    const r = await ask('list').catch(() => null)
    const p = atHome() && r && [...r.parties, ...r.open].find(p => !p.here && !closed.has(p.id) && (p.starts ? p.starts - Date.now() < 15 * 60000 : p.people.length))
    const key = p ? JSON.stringify([p.id, p.name, p.media?.title, p.people, Math.ceil((p.starts || 0) / 60000)]) : ''
    if (!p) return clear()
    if (banner?.dataset.key === key) return
    clear()
    style()
    const min = Math.max(1, Math.ceil((p.starts - Date.now()) / 60000))
    const text = p.starts ? `${p.name} starts in ${min} min` : `${p.people.slice(0, 2).join(' and ')}${p.people.length > 2 ? ` and ${p.people.length - 2} more` : ''} ${p.people.length > 1 ? 'are' : 'is'} in ${p.name}`
    const mine = banner = el('div', { className: 'party-banner', role: 'status' },
      el('div', {}, el('b', { textContent: text }), el('small', { textContent: p.media?.title || 'Nothing playing yet' })),
      el('button', { type: 'button', textContent: 'Join', onclick: async e => {
        e.target.disabled = true
        try { await ask('join', { party: p.id }); mine.firstChild.replaceChildren(el('b', { textContent: 'Joining…' }), el('small', { textContent: 'It opens here by itself.' })); setTimeout(look, 5000) } catch (err) { mine.firstChild.replaceChildren(el('b', { textContent: err.message })) }
      } }),
      el('button', { type: 'button', textContent: '×', title: 'Hide', 'aria-label': 'Hide', onclick: () => { closed.add(p.id); sessionStorage.setItem('party-closed', JSON.stringify([...closed])); clear() } }))
    banner.dataset.key = key
    document.body.append(banner)
  }
  // A page left open while Jellyfin restarted. Never over a playing film.
  let next
  async function alive() {
    clearTimeout(next)
    if (document.hidden) return
    const now = await fetch(new URL('Boot', src), { cache: 'no-store' }).then(r => r.ok ? r.text() : '').catch(() => '')
    const up = /^[0-9a-f]{32}$/.test(now)
    const watching = document.querySelector('.videoPlayerContainer:not(.hide)')
    if (!up || now === boot || watching) { clearTimeout(next); next = setTimeout(alive, up && now === boot ? 60000 : 5000); return }
    if (restarted) return
    restarted = true
    clear()
    style()
    const bar = el('div', { className: 'party-banner party-restarted', role: 'status' },
      el('div', {}, el('b', { textContent: 'Jellyfin was restarted' }), el('small', { textContent: 'Reload to see everything again.' })),
      el('button', { type: 'button', textContent: 'Reload', onclick: () => location.reload() }),
      el('button', { type: 'button', textContent: '×', title: 'Hide', 'aria-label': 'Hide', onclick: () => bar.remove() }))
    document.body.append(bar)
  }
  if (boot) { next = setTimeout(alive, 5000); document.addEventListener('visibilitychange', alive) }

  const visit = () => { if (!atHome()) return clear(); timer ||= setInterval(look, 20000); look() }
  addEventListener('hashchange', visit)
  document.addEventListener('visibilitychange', () => { if (!document.hidden) visit() })

  document.addEventListener('viewshow', e => {
    visit()
    if (e.target.classList?.contains('itemDetailPage') || e.target.id === 'itemDetailPage') show(e.target).catch(() => {})
  })
})()
