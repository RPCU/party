# RPCU Party

Watch or listen together, each in the app they like.

- Paste a **YouTube** or **YouTube Music** link: it plays in everyone's browser,
  a few hundredths of a second apart.
- Search a **Jellyfin** film or paste its link: it opens by itself in the Jellyfin
  app each person already uses (browser, TV, phone, Moonfin, jellyfin-mpv-shim),
  and Jellyfin keeps them together. A show or a season queues all its episodes.
- An invite link is all friends need. Whoever comes late catches up without
  stopping the others; whoever loads slowly is waited for, but not for ever.
- Already watching something in a Jellyfin app? The party goes on with it, from
  where you are.
- The next episode of a show queues itself, after what people picked.
- A queue with votes, and a party everyone controls or the host alone.
- A tickbox at the start posts the invite link in a Discord channel. The message
  then follows the party: what plays, how much is queued, its name. It is
  deleted when the party is over.
- mpv can follow a party too, and so can any [program](#programs).

One static Go binary, standard library only, and one JSON file for the data.
Run a single replica.

## How it keeps time

The server says where the media is at a given moment. Every player measures how
far its clock is from the server's, so a start set 0.6 s ahead begins at the same
instant everywhere. Before a start each player loads until it really plays, stops
and goes back: only then is it ready. A small drift is corrected with a short
change of speed, a big one with a jump.

## Settings

| Variable                    | Default            | Description                                                            |
| --------------------------- | ------------------ | ---------------------------------------------------------------------- |
| `PARTY_PUBLIC_URL`          | required           | Address of the page, `https://…`. Sign-in returns to `/auth/callback`. |
| `PARTY_OIDC_ISSUER`         | required           | OpenID Connect provider.                                               |
| `PARTY_OIDC_CLIENT_ID`      | required           |                                                                        |
| `PARTY_OIDC_CLIENT_SECRET`  | required           | Also encrypts the sessions: changing it signs everyone out.            |
| `PARTY_JELLYFIN_URL`        |                    | Jellyfin, as the server reaches it. Empty: YouTube only.               |
| `PARTY_JELLYFIN_PUBLIC_URL` | the one above      | Jellyfin, as people reach it.                                          |
| `PARTY_JELLYFIN_API_KEY`    |                    | The bridge's key, see below.                                           |
| `PARTY_DISCORD_WEBHOOK`     |                    | Channel for new parties, when their host asks. Empty: no tickbox.      |
| `PARTY_DATA_FILE`           | `/data/party.json` |                                                                        |
| `PARTY_LISTEN_PORT`         | `8080`             |                                                                        |
| `PARTY_DEMO`                | `false`            | Nothing saved, no sign-in: the cookie `demo` is your name.             |

Signing out ends that browser's session on the server. Every hour the server asks
the provider whether each account still works, and cuts off the browsers and
linked programs of one that doesn't. This needs the refresh token grant; without
it, or once the provider forgot the sign-in, people sign in again after 14 days.

A proxy in front must not cut long answers: the page keeps one open.

## Jellyfin

`jellyfin-bridge/` is a small Jellyfin plugin, built for one Jellyfin version
(see `PartyBridge.csproj`). It lets RPCU Party put apps in a SyncPlay group.

- Copy `PartyBridge.dll` to `plugins/RPCU Party Bridge_1.0.0.0/` in Jellyfin's
  data folder.
- Give Jellyfin `PARTY_BRIDGE_KEY`, 24 characters or more, and RPCU Party the same
  value. The key opens the bridge and nothing else in Jellyfin.
- If people signed in with an older version of Jellyfin Security, their links have
  no issuer: set `PARTY_BRIDGE_PROVIDER` to the plugin's id of the same provider.
- Accounts are matched through the sign-in links that the Jellyfin Security
  plugin keeps, never by name. Sign in to Jellyfin once with the same account.

## On the desktop, with mpv

The same program follows a party from a terminal, in mpv:

```sh
party link                                # once: accept in the browser
party follow https://party.rpcu.io/p/…    # an invite link
party start https://youtu.be/…            # prints an invite link
```

Pausing or moving in mpv does it for everyone. `--socket` uses an mpv that is
already open (`party start --at SECONDS LINK` starts from where it is; `--play` starts without
waiting for friends, and more links are queued), and `--json` is for desktops that show the party themselves: one
JSON object per line comes out, commands go in, and it leaves when they end.
Music then plays without a window. It needs mpv and yt-dlp, and
plays YouTube only: films open in your Jellyfin app.

## Programs

A desktop program follows a party like a page does.

1. `POST /api/link` `{"name":"My player"}` gives a `code`, a `secret` and a `url`.
   Open the `url` in the browser; the person approves.
2. `POST /api/link/claim` `{"secret":"…"}` answers 202 until then, and then once a
   `token`. Send it as `Authorization: Bearer …` from now on.
3. `GET /api/me` lists the person's parties; `POST /api/parties` starts one
   (`name`, `link`, `position`, `play`, `then`, `announce`) and `DELETE /api/parties/{id}` ends it, for its host.
4. `GET /api/parties/{id}/events?member=<random id>&device=<name>&plays=1` streams
   `state` events. `position` (s) is where the media is at `at` (ms, server time,
   `GET /api/time`), and time goes on while `running`.
   A `beat` comes every 15 s: after 40 s of silence, connect again.
5. When `rev` changes, load, then `POST /api/parties/{id}/do`
   `{"do":"ready","member":"…","rev":1,"ready":true,"length":212}`. Say
   `"ready":false` when it stalls. Other commands: `play`, `pause`, `seek`
   (`position`), `next`, `stop`, `add` (`link`), `clear`, `ended`, `leave`.

## Development

```sh
devenv shell -- go run .   # http://127.0.0.1:8080, no sign-in
devenv shell -- go test ./...
```
