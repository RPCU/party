// A Jellyfin code: you type it in a Jellyfin app where you are signed in, and
// Jellyfin tells RPCU Party who you are.

async function post(path, body) {
  const res = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body ?? {}) })
  const data = await res.json().catch(() => ({}))
  return { status: res.status, data, error: res.ok ? '' : data.error || 'RPCU Party did not answer. Try again.' }
}

const el = (tag, props, ...children) => { const e = Object.assign(document.createElement(tag), props); e.append(...children); return e }

// quick shows a code in box and returns the answer once it was accepted. It
// throws when the code is too old, and returns nothing once open() is false.
export async function quick(box, path, jellyfin, body, open = () => true) {
  const asked = await post(path, body)
  if (asked.error) throw new Error(asked.error)
  const { code } = asked.data
  box.replaceChildren(
    el('p', {}, 'Accept this code in Jellyfin: click below, or type it in any app where you are signed in, under your profile, Quick Connect.'),
    el('output', { className: 'code', ariaLabel: `Code ${[...code].join(' ')}` }, `${code.slice(0, 3)} ${code.slice(3)}`),
    el('a', { className: 'btn primary', href: `${jellyfin}/web/#/quickconnect?code=${code}`, target: '_blank', rel: 'noopener' }, 'Accept it in the browser'),
    el('p', { className: 'hint' }, 'Only accept a code you asked for yourself. This page goes on by itself.'))
  let missed = 0
  while (open()) {
    await new Promise(r => setTimeout(r, 2000))
    if (!open()) return
    const r = await post(`${path}/check`).catch(() => ({ status: 0 }))
    if (r.status === 200) return r.data
    if (r.status === 202) missed = 0
    else if (r.status === 0 || r.status >= 500) { if (++missed > 15) throw new Error(r.error || 'RPCU Party did not answer. Try again.') } // a restart
    else throw new Error(r.error)
  }
}
