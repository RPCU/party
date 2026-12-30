// Whether this browser plays a film's video as it is, as Jellyfin's web player
// decides it (its device profile, Jellyfin Web 12.4). Jellyfin converts what it
// can't, while it plays, which a big film can be too slow for. The same rules are
// in jellyfin-bridge/button.js: change both together.

// converts tells why this browser can't play a version's video as it is, or ''.
// v is { codec, profile, bitDepth, range }; can is canPlayType; hdr is whether
// the web player sends HDR to this browser.
export const converts = (v, can, hdr) => {
  if (!v) return ''
  const codec = (v.codec || '').toLowerCase(), profile = (v.profile || '').toLowerCase(), deep = (v.bitDepth || 8) > 8 || /10/.test(profile)
  const range = v.range || 'SDR'
  const ok = t => !!can(`video/mp4; codecs="${t}"`).replace(/no/, '')
  const fine = {
    h264: !deep,
    hevc: (ok('hvc1.1.L120') || ok('hev1.1.L120') || ok('hvc1.1.0.L120') || ok('hev1.1.0.L120')) && (!deep || ok('hvc1.2.4.L123') || ok('hev1.2.4.L123')),
    av1: ok('av01.0.15M.08') && ok('av01.0.15M.10'),
    vp9: !!can('video/webm; codecs="vp9"').replace(/no/, ''),
  }[codec]
  if (!fine) return { h264: '10-bit H.264 video', hevc: `${deep ? '10-bit ' : ''}HEVC video`, av1: 'AV1 video', vp9: 'VP9 video' }[codec] || `${{ mpeg2video: 'MPEG-2', mpeg4: 'MPEG-4', msmpeg4v3: 'DivX', vc1: 'VC-1', wmv3: 'WMV' }[codec] || codec.toUpperCase().replace(/[^A-Z0-9.-]/g, '') || 'its'} video`
  // Dolby Vision plays from its HDR10 or SDR layer, when it has one.
  if (/^DOVI$|DOVIInvalid|DOVIWithEL$/.test(range)) return 'Dolby Vision video'
  if (/HDR10|HLG/.test(range) && !hdr) return 'HDR video'
  return ''
}

// hdr is whether Jellyfin's web player sends HDR to this browser.
export const hdr = (ua => {
  const mac = /Macintosh/.test(ua), mobile = /Mobi|Android|iPhone|iPad|iPod/.test(ua)
  const v = re => +(ua.match(re)?.[1] || 0)
  if (/Edg\//.test(ua)) return v(/Edg\/(\d+)/) >= 121
  if (/Firefox\//.test(ua)) return mac && v(/Firefox\/(\d+)/) >= 100
  if (/Chrome\//.test(ua)) return !mobile
  return /Safari\//.test(ua) && (mac || /iPhone|iPad|iPod/.test(ua))
})(globalThis.navigator?.userAgent || '')

// here tells why this browser would have a film converted: '' when one of its
// versions plays as it is, or when nothing is known of them.
export const here = videos => {
  if (!videos?.length || !globalThis.document) return ''
  const video = document.createElement('video'), can = t => video.canPlayType(t)
  const why = videos.map(v => converts(v, can, hdr))
  return why.some(w => !w) ? '' : why[0]
}
