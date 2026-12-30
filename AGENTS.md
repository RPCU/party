# AGENTS.md

- Go, standard library only. No build step for the page: plain CSS and two
  JavaScript modules in `web/static`, embedded.
- `internal/room` is the party and its clock: no HTTP, tested with `synctest`.
  `internal/server` the page, API and live events, `internal/jellyfin` what puts
  people's apps in a SyncPlay group and follows it, `internal/media` the links,
  `internal/store` the JSON file and linked programs, `internal/auth` the sign-in.
- `internal/follow` + `cmd/desktop.go`: a party in mpv, for terminals and nixbook's
  side panel. Its `--json` lines are what the panel reads: change both together.
- `web/static/sync.js` is the clock and the YouTube player, `app.js` the page.
- `jellyfin-bridge/` is the Jellyfin plugin (C#, .NET 10).

## Check

```sh
devenv shell -- bash -c 'gofumpt -l . && go vet ./... && go test -race ./...'
devenv shell -- dotnet build jellyfin-bridge -c Release # and -p:JellyfinVersion=10.11.11
```

Timing can't be judged by the tests alone: open two browsers with the cookie
`demo` set to two names, and compare `partyPlayer.yt.getCurrentTime()` with
`partyPlayer.goal()`. From a datacenter address YouTube only sends about the first
minute of a video.

## Rules

- `room.changed` runs with the room locked: it must not block nor call the room.
- A player only speaks for itself: `hub.owns` checks the member's owner.
- The party's id is the invitation. Never send it to YouTube (`Referrer-Policy`)
  or write it to a log above Info. Discord only gets it when the host ticks the box.
- An open party (`State.Open`, host only, off by default) shows its id to everyone
  signed in, on the home page and in Jellyfin's button, while someone is in it.
- `/api/app/{what}` is for the plugin's button in Jellyfin's web page: the plugin
  vouches for the account with the bridge's key. `sitIn` makes the app a member
  (`app-<subject>`) without our page; `keepApps` drops it once the app left.
- `PageButton.cs` adds `button.js` to Jellyfin's `index.html` on its way out, when
  `PARTY_URL` is set. Jellyfin's native apps don't show it.
  Its button sits in `.rpcu-actions`, a row shared with Jellysweep's plugin. The tag
  carries `Boot`, new at every start: a page older than the server offers a reload.
- A planned party (`State.Starts`) plays nothing until `keepPlans` begins it, or the
  host does early. `Going` is who said they come. Discord gets a new message 15
  minutes before, in place of the first: an edited one notifies nobody.
- `keepNext` queues the next episode once per media, only in an empty queue:
  without one the party ends with the episode and lets go of everyone's app.
- `keepPosts` edits the Discord message every few seconds at most, only when it
  would say something else. Its id is saved, so a restart changes nothing.
- The Discord webhook is a secret: never in an error, a log or the page.
- `PairedFiles.cs` makes other servers' titles (MSFP Federation) play in Moonfin,
  which asks for a film without a sign-in unless its source is remote.
- The bridge answers 404 without its key, and matches accounts by sign-in link
  (issuer + subject), never by name: names can be chosen.
- `Supervisor.Account` finds someone's Jellyfin account: the shared sign-in first,
  then the one linked with a Quick Connect code. RPCU itself runs with `openid`.
- People who sign in with Jellyfin have the subject `jellyfin:<id>`; the provider may
  not use that prefix. A code is only for the browser and the person that asked, and
  the token Jellyfin gives for it is ended at once, never kept.
- Whether a browser plays a film as it is: `web/static/convert.js` (the party page,
  per person before play: `Seat.Browser`) and `converts` in `jellyfin-bridge/button.js`
  (film pages) hold the same rules, copied from Jellyfin Web's device profile: change
  both together, and check them again when Jellyfin Web changes.
- Apps only say what they play when they start something (`PlaybackInfo`):
  `Profiles.cs` keeps each device's last profile and bitrate limit (on disk,
  `PartyBridge.profiles.json`) and runs Jellyfin's `StreamBuilder` with it for the
  party's film: `Device.Converts` → `Seat.Converts`, shown before play. Only the
  video counts; Dolby Vision with an HDR10/SDR layer that the app plays is not a
  conversion (Jellyfin drops Dolby Vision and keeps the video). A device that
  never played anything is unknown. `Seat.Slow` is the real conversion, measured
  while it plays.
- The plugin is built against one Jellyfin version: rebuild it with each upgrade,
  before Jellyfin itself is upgraded.
- In Jellyfin, "resume" sometimes needs saying twice (the second one stops
  waiting for apps that never answered): `Supervisor.follow` does it.
- The party's time in Jellyfin is the group's (`Clock.cs`, a private field of Jellyfin:
  without it `follow` goes by what the apps say). Jellyfin moves an app's position on
  by itself, so only `Told` (`Reports`) shows a frozen app. `gather` puts an app that
  is 3 s off back in place, alone: Moonfin on Android TV often stays frozen when a
  pause ends, and pausing and playing it again doesn't help: it reopens the film,
  and a start closes the one that is open. An app that plays the film of a paused party
  starts the party: a group would only stop it. Before a new film the bridge tells the apps that the group waits:
  Jellyfin doesn't, and Moonfin 3.2.0 then never says it is ready (12 s lost).
- One replica: the parties live in memory and one file.
- OpenChoreo alerts on any `ERROR` log line: use Warn unless data is lost.
- The CSP allows YouTube's script and frame, no inline script or style. Texts go
  through `textContent`.
- The palette is the RPCU homepage's. Check dark, light and mobile.
- Pushing to `main` builds `zot.rpcu.io/public/party:<8-char SHA>`. Promotion to
  `public`, the production cluster, is manual. See hestia.
- `card.go` answers chat apps that preview a link, without sign-in: never the
  party's name or who is in it.
- **Everyone always waits** for who loads (user's decision: no switch for it). The
  room waits `grace` (20 s) for a YouTube player. In Jellyfin, an app that has to
  reopen the film pauses its group (`table.hold`): the room is then Playing but not
  Running, and `holding` goes on once the app closed the film and has it again, or
  after `patience`. At most `maxWaits` per person and film, not when nobody else
  watches, and not when another Moonfin for Android TV is in the group: a pause can
  leave that one stuck.
- `Seat.Health` and `Behind` come from what the app itself reported, never from
  Jellyfin's guess. Reports from before an app was helped don't count.
- Reactions go through `stream.add`: `send` keeps only the latest event of a kind.
- **The chat** (`server/chat.go`, `static/chat.js`) is in memory only: gone with the
  party and after a restart. It must never reach the log, the history or Discord.
  Everyone deletes their own messages, the host all. Show text with `textContent`.
- **Sounds** (`static/sounds.js`) are made with Web Audio, so there are no files and the
  CSP needs no `media-src`. A new reaction needs a recipe there. Only live events ring,
  never the messages loaded with the page.
- Moonfin on Android TV gives `DisplayMessage` to Android's notifications, which a
  TV doesn't show over a film: that is why it isn't in `brief`.
- History (`store/history.go`) is only for those who took part. An evening has its
  own id: the party's id is an invitation and must not come out there.
- Tracks are changed for the asker's own app only, and only listed when the app
  says that it takes the command.
- **Tracks are kept for a show** (`jellyfin/taste.go`, `store/taste.go`), for each
  person, by language, title and forced: never by index, episodes differ. `tune`
  sets them once the app has the episode open, at most `maxTunes` times. A track
  changed in the app itself, seen twice, becomes the new choice: never fight the
  person. After a reopen the app has its own choice again, so tuning starts over.
- **MPV Shim can be deaf** (3.3.0): when its mpv is closed as it joins, it fails
  half way, plays on its own and ignores every command, while Jellyfin counts it
  in. `rejoin` sends it the GroupJoined update once more. It never leaves the group
  for that: a group of one would be gone.
- **Apps that can't play in a group** (`Stand.cs`: Jellyfin for Android TV, Swiftfin,
  and any app that hasn't answered as one 5 s after it joined): the bridge stands in
  for them. It says "ready" in their place and drives them with remote-control
  commands, about a second exact. Jellyfin for Android TV takes pause and play both as
  a toggle: never send one twice before the app reported. Pressing pause, play or
  moving in such an app counts for everyone; closing the film leaves the group.
  Small corrections only where nobody sees them: once in a pause (`_aligned`) and
  once right after a start (`_start`).
- **A frozen Moonfin on Android TV** is reopened after one report that didn't move
  (`opensAfresh`, `check`). Other apps may report late: they get two.
- **Test my player** (`jellyfin/trial.go`) uses an invisible party of its own, so it
  goes the same way as a real one. It ends when the real film starts, and the place
  in the film is given back (`Memory`). Steps are what the app reported.
- **Reactions in the app** go by Jellyfin's `DisplayMessage`, only to apps in `brief`:
  others cover the film (Moonfin on Apple's devices), and the plain MPV Shim doesn't
  take it. nixbook's does and hands it to the desktop, which knows the form
  "emoji name", three spaces between two: keep it. Look at
  what an app does with it before adding it.
- **A film that its watcher closes pauses the party** when nobody else watches
  (`closed`, `quit`, status `shut`); play opens it again there. With others in it,
  only that person leaves. A group that is gone means a restart of Jellyfin only if
  Jellyfin was away just before (`table.down`): it was reopened by itself until
  2026-12-28.
