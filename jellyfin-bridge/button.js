// "Watch together" on the page of a film, an episode, a season or a show.
(() => {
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
    .party-box button:disabled { opacity: .5; }` }))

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
      const { parties, open } = await ask('list', { item: item.Id })
      const everyone = el('input', { type: 'checkbox' })
      const row = p => el('div', { className: 'party-row' },
        el('div', {}, p.name, el('small', { textContent: [p.media?.title || 'Nothing playing', p.people.join(', ')].filter(Boolean).join(' · ') })),
        el('button', { type: 'button', textContent: 'Join', onclick: run(async () => { const r = await ask('join', { party: p.id }); say(`Joining “${r.name}”. It opens here by itself.`, ...invited(r)) }) }),
        el('button', { type: 'button', textContent: 'Add', title: `Add this to ${p.name}`, onclick: run(async () => { const r = await ask('add', { party: p.id, item: item.Id }); say(r.added > 1 ? `Added ${r.added} episodes to “${r.name}”.` : `Added to “${r.name}”.`, ...invited(r)) }) }))
      body.replaceChildren(...[
        el('label', {}, everyone, 'Everyone signed in to RPCU Party can see and join it'),
        el('button', { type: 'button', className: 'party-main', textContent: 'Start a party', onclick: run(async () => {
          const r = await ask('start', { item: item.Id, open: everyone.checked })
          say('Your party starts here in a moment. Send the link to your friends: they can join at any time.', ...invited(r))
        }) }),
        parties.length && el('h3', { textContent: 'Your parties' }), ...parties.map(row),
        open.length && el('h3', { textContent: 'Open parties' }), ...open.map(row),
      ].filter(Boolean))
    } catch (e) { failed(e) }
  }

  async function show(page) {
    const id = new URLSearchParams(location.hash.split('?')[1] || location.search).get('id')
    const bar = page.querySelector('.mainDetailButtons')
    if (!id || !bar || !window.ApiClient) return
    bar.querySelector('.btnParty')?.remove()
    const item = await ApiClient.getItem(ApiClient.getCurrentUserId(), id)
    if (!kinds.includes(item.Type) || item.LocationType === 'Virtual' || bar.querySelector('.btnParty')) return
    const button = el('button', { type: 'button', className: 'button-flat btnParty detailButton emby-button', title: 'Watch together', onclick: () => dialog(item) },
      el('div', { className: 'detailButton-content' }, el('span', { className: 'material-icons detailButton-icon groups', 'aria-hidden': 'true' })))
    button.setAttribute('aria-label', 'Watch together')
    bar.insertBefore(button, bar.querySelector('.btnMoreCommands'))
  }

  document.addEventListener('viewshow', e => {
    if (e.target.classList?.contains('itemDetailPage') || e.target.id === 'itemDetailPage') show(e.target).catch(() => {})
  })
})()
