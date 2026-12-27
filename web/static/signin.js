import { quick } from './quick.js'

const page = document.getElementById('signin')
const box = document.getElementById('quick')
const button = document.getElementById('jellyfin')

button.addEventListener('click', async () => {
  button.hidden = true
  try {
    const { next } = await quick(box, '/auth/jellyfin', page.dataset.jellyfin, { next: page.dataset.next })
    location.assign(next)
  } catch (e) {
    box.replaceChildren(Object.assign(document.createElement('p'), { textContent: e.message, role: 'alert' }))
    button.textContent = 'Get a new code'
    button.hidden = false
    button.focus()
  }
})
