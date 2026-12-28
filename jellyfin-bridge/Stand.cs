using System.Collections.Concurrent;
using MediaBrowser.Controller.Session;
using MediaBrowser.Controller.SyncPlay;
using MediaBrowser.Controller.SyncPlay.PlaybackRequests;
using MediaBrowser.Controller.SyncPlay.Requests;
using MediaBrowser.Model.Session;
using MediaBrowser.Model.SyncPlay;

namespace PartyBridge;

/// <summary>
/// Stands in for an app that can't play in a group (Jellyfin for Android TV,
/// Swiftfin): it answers the group for it, and drives it with the commands of a
/// remote control. Without this the group waits for an app that never answers.
/// </summary>
internal sealed class Stand
{
    private const long Second = TimeSpan.TicksPerSecond;

    private static readonly string[] Mute = ["Jellyfin Android TV", "Android TV", "Swiftfin", "Jellyfin Roku"];
    private static readonly string[] Able = ["Jellyfin Web", "Jellyfin Desktop", "Jellyfin Media Player", "Jellyfin MPV Shim", "Jellyfin Android", "Jellyfin iOS", "Jellyfin Mobile", "Moonfin"];
    private static readonly ConcurrentDictionary<string, Stand> All = new();
    private static readonly ConcurrentDictionary<string, bool> Spoke = new();

    // How long a device takes to play after a move, in seconds: it gets closer each time.
    private static readonly ConcurrentDictionary<string, double> Leads = new();

    private readonly ISyncPlayManager _groups;
    private readonly ISessionManager _sessions;
    private readonly string _id;
    private readonly Guid _group;
    private readonly DateTime _since = DateTime.UtcNow;
    private readonly CancellationTokenSource _over = new();

    private Guid _item;          // what it was told to open
    private DateTime _opened;    // and when
    private long _length;
    private int _opens;
    private bool _loaded;        // it plays that
    private DateTime _gone;      // since when it doesn't any more
    private bool _settled;       // it does what was asked: another change is its owner's
    private GroupStateType _state;
    private DateTime _pressed;   // when it was told to pause or play
    private DateTime _moved;     // when it was told to move
    private long _target = -1;   // where a waiting group is
    private DateTime _wait;      // since when it could get ready for that
    private DateTime _ready;
    private DateTime _judged;    // the last report that was looked at
    private long _at;            // and its position
    private int _off;            // how often in a row it was elsewhere
    private int _moves;
    private bool _learn;         // that move tells how long a move takes: nothing else happened since
    private bool _start;         // it just started: one small move is not noticed now
    private bool _aligned;       // it was put exactly in place in this pause
    private volatile string? _asked;

    private Stand(ISyncPlayManager groups, ISessionManager sessions, string id, Guid group)
    {
        _groups = groups;
        _sessions = sessions;
        _id = id;
        _group = group;
    }

    /// <summary>An app spoke as one in a group does: it needs nobody.</summary>
    internal static void Heard(string client, string device)
    {
        if (Spoke.Count < 5000)
        {
            Spoke[client + "|" + device] = true;
        }
    }

    /// <summary>Whether an app surely can't play in a group.</summary>
    internal static bool Needs(SessionInfo s) => Mute.Any(m => (s.Client ?? string.Empty).StartsWith(m, StringComparison.OrdinalIgnoreCase));

    private static bool Speaks(SessionInfo s) => Spoke.ContainsKey(s.Client + "|" + s.DeviceId)
        || (!Needs(s) && Able.Any(m => (s.Client ?? string.Empty).StartsWith(m, StringComparison.OrdinalIgnoreCase)));

    /// <summary>An app was put in a group.</summary>
    internal static void Start(ISyncPlayManager groups, ISessionManager sessions, SessionInfo s, Guid group)
    {
        if (Speaks(s))
        {
            return;
        }

        var mine = new Stand(groups, sessions, s.Id, group);
        All.AddOrUpdate(s.Id, mine, (_, old) =>
        {
            old._over.Cancel();
            return mine;
        });
        _ = Task.Run(mine.Run);
    }

    /// <summary>An app is taken out of its group.</summary>
    internal static void End(string session)
    {
        if (All.TryRemove(session, out var x))
        {
            x._over.Cancel();
        }
    }

    /// <summary>Helps an app that isn't where its group is. False when it has nobody standing in.</summary>
    internal static bool Help(string session, string what)
    {
        if (!All.TryGetValue(session, out var x) || !x.Acts(x.Session()))
        {
            return false;
        }

        x._asked = what;
        return true;
    }

    private SessionInfo? Session() => _sessions.Sessions.FirstOrDefault(s => s.Id == _id);

    // An unknown app gets a moment to answer for itself.
    private bool Acts(SessionInfo? s) => s is not null && !Speaks(s) && (Needs(s) || DateTime.UtcNow - _since > TimeSpan.FromSeconds(5));

    private async Task Run()
    {
        while (!_over.IsCancellationRequested)
        {
            try
            {
                if (Session() is not { } s || Speaks(s) || _groups.GetGroup(s, _group) is not { } info || !info.Participants.Contains(s.UserName))
                {
                    break;
                }

                if (Acts(s))
                {
                    await Look(s, info.State).ConfigureAwait(false);
                }
            }
            catch (Exception)
            {
                // An app that just closed, or can't open this: the next look sees.
            }

            await Task.Delay(100).ConfigureAwait(false);
        }

        All.TryRemove(new KeyValuePair<string, Stand>(_id, this));
        _over.Dispose();
    }

    private async Task Look(SessionInfo s, GroupStateType state)
    {
        if (Clock.Place(_groups, _group) is not { } g || g.Item == Guid.Empty)
        {
            return;
        }

        var now = DateTime.UtcNow;
        var goal = g.Position + (state == GroupStateType.Playing ? Math.Max(0, (now - g.When).Ticks) : 0);
        if (g.Item != _item)
        {
            (_item, _opens, _loaded, _opened, _gone) = (g.Item, 0, false, default, default);
            (_target, _wait, _moves, _off, _judged) = (-1, default, 0, 0, default);
        }

        if (state != _state)
        {
            (_state, _settled, _target, _off) = (state, false, -1, 0);
            (_start, _aligned, _learn) = (state == GroupStateType.Playing, false, false);
        }

        if (state == GroupStateType.Idle)
        {
            return;
        }

        var asked = Interlocked.Exchange(ref _asked, null);
        if (asked == "close")
        {
            (_loaded, _opens, _opened) = (false, 3, now); // until it is told to open something
            await Tell(PlaystateCommand.Stop, null).ConfigureAwait(false);
            return;
        }

        if (asked == "reopen")
        {
            (_loaded, _opens, _opened) = (false, 0, default);
        }

        var there = s.NowPlayingItem?.Id == _item;
        if (!_loaded)
        {
            // Its report says that it really plays, not just that it opens.
            if (there && asked is null && Reports.Raw(_id) is { } r && r.At > _opened)
            {
                (_loaded, _moved, _pressed, _judged, _at) = (true, default, default, r.At, r.Position);
            }
            else
            {
                if (now - _opened > TimeSpan.FromSeconds(20) && _opens < 3)
                {
                    _opened = now;
                    _opens++;
                    var ahead = state == GroupStateType.Playing ? 3 * Second : 0;
                    await _sessions.SendPlayCommand(string.Empty, _id, new PlayRequest { ItemIds = [_item], PlayCommand = PlayCommand.PlayNow, StartPositionTicks = goal + ahead }, CancellationToken.None).ConfigureAwait(false);
                }

                return;
            }
        }

        if (!there)
        {
            // Its owner closed the film, or it is over there.
            _gone = _gone == default ? now : _gone;
            var length = _length;
            if (now - _gone > TimeSpan.FromSeconds(3) && !(length > 0 && goal > length - (30 * Second)))
            {
                _groups.LeaveGroup(s, new LeaveGroupRequest(), CancellationToken.None);
            }

            return;
        }

        _gone = default;
        _length = s.NowPlayingItem?.RunTimeTicks ?? 0;
        if (Reports.Raw(_id) is not { } told)
        {
            return;
        }

        var paused = s.PlayState?.IsPaused ?? false;
        var fresh = told.At > _judged;
        var (before, when) = (_at, _judged);
        (_at, _judged) = (told.Position, told.At);

        if (state == GroupStateType.Waiting)
        {
            await Prepare(s, g, paused, told, now).ConfigureAwait(false);
            return;
        }

        if (paused != (state == GroupStateType.Paused))
        {
            if (_settled && told.At > _pressed + TimeSpan.FromMilliseconds(500))
            {
                // Pressed in the app: it is for everyone.
                _settled = false;
                _pressed = now;
                _groups.HandleRequest(s, paused ? new PauseGroupRequest() : new UnpauseGroupRequest(), CancellationToken.None);
            }
            else if (state == GroupStateType.Paused || now >= g.When - TimeSpan.FromMilliseconds(150))
            {
                await Press(state == GroupStateType.Paused, told.At, now).ConfigureAwait(false);
            }

            return;
        }

        var lead = Leads.GetValueOrDefault(_id, 1);
        var quiet = now - _moved > TimeSpan.FromSeconds(4);
        if (_settled && fresh && quiet && when != default)
        {
            var went = told.Position - before;
            var jump = went - (paused ? 0 : (told.At - when).Ticks);
            if (went < -2 * Second || jump > 5 * Second)
            {
                // Moved in the app: everyone goes there.
                _moved = now;
                _groups.HandleRequest(s, new SeekGroupRequest(told.Position), CancellationToken.None);
                return;
            }
        }

        if (!_settled)
        {
            (_settled, _off) = (true, 0);
        }

        var off = (double)(told.Position - (goal - (paused ? 0 : (now - told.At).Ticks))) / Second;
        if (paused)
        {
            // Nobody sees a move in a pause: what is left of the distance goes here.
            if (Math.Abs(off) > (_aligned ? 1 : 0.3) && quiet)
            {
                _aligned = true;
                await Move(goal, now).ConfigureAwait(false);
            }

            return;
        }

        if (asked == "nudge")
        {
            await Move(goal + (long)(lead * Second), now).ConfigureAwait(false);
            return;
        }

        // Half a second of silence is worse than a second of distance: it moves
        // only when it stays away, and less easily each time that didn't help.
        if (!fresh || now - _moved < TimeSpan.FromSeconds(5) || told.At < _moved + TimeSpan.FromSeconds(2))
        {
            return;
        }

        if (_learn && Math.Abs(off) < 5)
        {
            Leads[_id] = lead = Math.Clamp(lead - (off * 0.8), 0, 5); // how that last move ended
            _learn = false;
        }

        if (_start && told.At > g.When + TimeSpan.FromSeconds(1))
        {
            _start = false;
            if (Math.Abs(off) > 0.6)
            {
                _moves++;
                await Move(goal + (long)(lead * Second), now).ConfigureAwait(false);
                return;
            }
        }

        _off = Math.Abs(off) > (_moves < 4 ? 1.2 : 2.5) ? _off + 1 : 0;
        if (_off >= 2)
        {
            _moves++;
            await Move(goal + (long)(lead * Second), now).ConfigureAwait(false);
        }
    }

    // Prepare gets the app paused where the group waits, and then says so.
    private async Task Prepare(SessionInfo s, Place g, bool paused, (long Position, DateTime At) told, DateTime now)
    {
        if (_target != g.Position)
        {
            (_target, _wait, _ready) = (g.Position, now, default);
        }

        var late = now - _wait > TimeSpan.FromSeconds(8);
        if (!late && !paused)
        {
            await Press(true, told.At, now).ConfigureAwait(false);
            return;
        }

        if (!late && Math.Abs(told.Position - g.Position) > Second * 3 / 10)
        {
            if (now - _moved > TimeSpan.FromSeconds(3))
            {
                await Move(g.Position, now).ConfigureAwait(false);
            }

            return;
        }

        // Again now and then: someone else who joins makes the group ask again.
        if (now - _ready > TimeSpan.FromSeconds(1))
        {
            _ready = now;
            _groups.HandleRequest(s, new ReadyGroupRequest(now, g.Position, false, g.Entry), CancellationToken.None);
        }
    }

    // Jellyfin for Android TV takes pause and play both as the other one of what it
    // does: only once, until it said something since.
    private Task Press(bool pause, DateTime told, DateTime now)
    {
        var since = now - _pressed;
        if (since < TimeSpan.FromSeconds(2) || (told < _pressed + TimeSpan.FromMilliseconds(500) && since < TimeSpan.FromSeconds(12)))
        {
            return Task.CompletedTask;
        }

        _pressed = now;
        return Tell(pause ? PlaystateCommand.Pause : PlaystateCommand.Unpause, null);
    }

    private Task Move(long position, DateTime now)
    {
        (_moved, _off, _learn) = (now, 0, _state == GroupStateType.Playing);
        return Tell(PlaystateCommand.Seek, position);
    }

    private Task Tell(PlaystateCommand what, long? position)
        => _sessions.SendPlaystateCommand(string.Empty, _id, new PlaystateRequest { Command = what, SeekPositionTicks = position }, CancellationToken.None);

    /// <summary>Before an app leaves a paused group: it may not have heard of the pause yet.</summary>
    internal static async Task Leave(ISyncPlayManager groups, ISessionManager sessions, SessionInfo s, Guid group)
    {
        if (All.TryGetValue(s.Id, out var x) && x.Acts(s))
        {
            var pause = groups.GetGroup(s, group)?.State == GroupStateType.Paused && s.NowPlayingItem?.Id == x._item && s.PlayState?.IsPaused == false
                && DateTime.UtcNow - x._pressed > TimeSpan.FromSeconds(2);
            End(s.Id);
            if (pause)
            {
                await sessions.SendPlaystateCommand(string.Empty, s.Id, new PlaystateRequest { Command = PlaystateCommand.Pause }, CancellationToken.None).ConfigureAwait(false);
            }
        }

        End(s.Id);
    }
}

/// <summary>Where a group is: at Position since, or from, When.</summary>
internal readonly record struct Place(Guid Item, Guid Entry, long Position, DateTime When);
