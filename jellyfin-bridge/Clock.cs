using System.Collections;
using System.Collections.Concurrent;
using System.Reflection;
using MediaBrowser.Controller.Session;
using MediaBrowser.Controller.SyncPlay;
using MediaBrowser.Model.Session;
using MediaBrowser.Model.SyncPlay;
using Microsoft.AspNetCore.Mvc.Controllers;
using Microsoft.AspNetCore.Mvc.Filters;

namespace PartyBridge;

/// <summary>
/// Where each app said it was, and when, as it arrives. Jellyfin moves an app's
/// position on by itself between two reports, so a frozen app looks like it plays,
/// and its own progress event sometimes gives such a guess as the app's report.
/// </summary>
public sealed class Reports : IAsyncActionFilter
{
    private static readonly ConcurrentDictionary<string, (long Position, DateTime At)> Last = new();

    /// <summary>What an app last said of itself, if it is recent.</summary>
    internal static (long Position, long Age)? Of(string session)
        => Last.TryGetValue(session, out var r) && DateTime.UtcNow - r.At is { TotalMinutes: < 2 } age ? (r.Position, (long)age.TotalMilliseconds) : null;

    /// <summary>What an app last said of itself, and when it did.</summary>
    internal static (long Position, DateTime At)? Raw(string session) => Last.TryGetValue(session, out var r) ? r : null;

    /// <inheritdoc />
    public async Task OnActionExecutionAsync(ActionExecutingContext context, ActionExecutionDelegate next)
    {
        // What only an app that can play in a group says.
        if (context.ActionDescriptor is ControllerActionDescriptor { ControllerName: "SyncPlay", ActionName: "SyncPlayPing" or "SyncPlayReady" or "SyncPlayBuffering" } && context.HttpContext.User is { } who)
        {
            Stand.Heard(who.FindFirst("Jellyfin-Client")?.Value ?? string.Empty, who.FindFirst("Jellyfin-DeviceId")?.Value ?? string.Empty);
        }

        var said = context.ActionArguments.Values.FirstOrDefault(v => v is PlaybackProgressInfo or PlaybackStopInfo);
        var position = (said as PlaybackProgressInfo)?.PositionTicks;
        var at = DateTime.UtcNow;
        await next().ConfigureAwait(false);

        // Jellyfin fills in which app it was, by its token.
        switch (said)
        {
            case PlaybackProgressInfo { SessionId: { Length: > 0 } id } when said is not PlaybackStartInfo && position is { } p:
                Last[id] = (p, at);
                break;
            case PlaybackProgressInfo { SessionId: { Length: > 0 } id }:
                Last.TryRemove(id, out _);
                break;
            case PlaybackStopInfo { SessionId: { Length: > 0 } id }:
                Last.TryRemove(id, out _);
                break;
        }
    }
}

/// <summary>
/// A group's own clock, and commands for one of its apps. Jellyfin only shows a
/// group's name and state: the rest is behind a private field. Without it, RPCU
/// Party goes by what the apps say.
/// </summary>
internal static class Clock
{
    private static IGroupStateContext? Find(ISyncPlayManager groups, Guid id)
        => groups.GetType().GetField("_groups", BindingFlags.Instance | BindingFlags.NonPublic)?.GetValue(groups) is IDictionary all
            ? all[id] as IGroupStateContext
            : null;

    /// <summary>Where a group is now, and in what.</summary>
    internal static (long Position, Guid Item)? Now(ISyncPlayManager groups, Guid id, bool playing)
    {
        if (Find(groups, id) is not { } g)
        {
            return null;
        }

        lock (g) // as Jellyfin does
        {
            return (At(g, playing, DateTime.UtcNow), g.PlayQueue.GetPlayingItemId());
        }
    }

    /// <summary>What a group plays, and from where and when.</summary>
    internal static Place? Place(ISyncPlayManager groups, Guid id)
    {
        if (Find(groups, id) is not { } g)
        {
            return null;
        }

        lock (g)
        {
            return new Place(g.PlayQueue.GetPlayingItemId(), g.PlayQueue.GetPlayingItemPlaylistId(), g.PositionTicks, g.LastActivity);
        }
    }

    private static long At(IGroupStateContext g, bool playing, DateTime when)
        => g.PositionTicks + (playing ? Math.Max(0, (when - g.LastActivity).Ticks) : 0);

    /// <summary>
    /// Tells a group's apps that it waits for them. Jellyfin doesn't when a new film
    /// is what makes it wait, and an app that isn't told never says it is ready.
    /// </summary>
    internal static void Wait(ISyncPlayManager groups, SessionInfo as_, Guid id)
    {
        if (Find(groups, id) is not { } g)
        {
            return;
        }

        lock (g)
        {
            _ = g.SendGroupUpdate(as_, SyncPlayBroadcastType.AllGroup, new SyncPlayStateUpdate(id, new GroupStateUpdate(GroupStateType.Waiting, PlaybackRequestType.Play)), CancellationToken.None);
        }
    }

    /// <summary>Puts one app that plays back where its group is. The others notice nothing.</summary>
    internal static Task Nudge(ISyncPlayManager groups, ISessionManager sessions, string session, Guid id)
        => Send(groups, sessions, session, id, SendCommandType.Unpause);

    /// <summary>Makes one app close what it plays, and stay in the group.</summary>
    internal static Task Close(ISyncPlayManager groups, ISessionManager sessions, string session, Guid id)
        => Send(groups, sessions, session, id, SendCommandType.Stop);

    /// <summary>
    /// Makes one app close the film and open it again where its group is, playing or not.
    /// Moonfin's player on Android TV can get stuck after pause, seek, play: it says
    /// that it plays, and only a new player does.
    /// </summary>
    internal static async Task Reopen(ISyncPlayManager groups, ISessionManager sessions, SessionInfo app, Guid id)
    {
        var session = app.Id;
        await Send(groups, sessions, session, id, SendCommandType.Stop).ConfigureAwait(false);
        // Until it did, and a moment more.
        for (var i = 0; i < 12 && sessions.Sessions.FirstOrDefault(s => s.Id == session)?.NowPlayingItem is not null; i++)
        {
            await Task.Delay(100).ConfigureAwait(false);
        }

        await Task.Delay(300).ConfigureAwait(false);
        if (Find(groups, id) is not { } g)
        {
            return;
        }

        var playing = groups.GetGroup(app, id)?.State != GroupStateType.Paused;
        SyncPlayPlayQueueUpdate queue;
        lock (g)
        {
            var now = DateTime.UtcNow;
            var q = g.PlayQueue;
            queue = new(id, new PlayQueueUpdate(
                PlayQueueUpdateReason.NewPlaylist, now, q.GetPlaylist(), q.PlayingItemIndex, At(g, playing, now.AddSeconds(1.5)), playing, q.ShuffleMode, q.RepeatMode));
        }

        // First that the group plays: an app opens the film paused otherwise.
        var state = new SyncPlayStateUpdate(id, new GroupStateUpdate(playing ? GroupStateType.Playing : GroupStateType.Paused, PlaybackRequestType.Play));
        await sessions.SendSyncPlayGroupUpdate(session, state, CancellationToken.None).ConfigureAwait(false);
        await sessions.SendSyncPlayGroupUpdate(session, queue, CancellationToken.None).ConfigureAwait(false);
    }

    /// <summary>
    /// Tells an app again that it is in its group. MPV Shim (3.3.0) fails to join
    /// while its mpv is closed: it then plays the film on its own and ignores the
    /// group, which counts on it. By now the film has opened an mpv.
    /// </summary>
    internal static async Task Rejoin(ISyncPlayManager groups, ISessionManager sessions, SessionInfo app, GroupInfoDto group)
    {
        var id = group.GroupId;
        await sessions.SendSyncPlayGroupUpdate(app.Id, new SyncPlayGroupJoinedUpdate(id, group), CancellationToken.None).ConfigureAwait(false);

        // It asks for the server's time first, and takes no command until then.
        await Task.Delay(2500).ConfigureAwait(false);
        switch (groups.GetGroup(app, id)?.State)
        {
            case GroupStateType.Playing:
                await Nudge(groups, sessions, app.Id, id).ConfigureAwait(false);
                break;
            case GroupStateType.Waiting when Find(groups, id) is { } g:
                // The film it has already: it answers that it is ready.
                SyncPlayPlayQueueUpdate queue;
                lock (g)
                {
                    var q = g.PlayQueue;
                    queue = new(id, new PlayQueueUpdate(
                        PlayQueueUpdateReason.NewPlaylist, DateTime.UtcNow, q.GetPlaylist(), q.PlayingItemIndex, At(g, false, DateTime.UtcNow), false, q.ShuffleMode, q.RepeatMode));
                }

                await sessions.SendSyncPlayGroupUpdate(app.Id, queue, CancellationToken.None).ConfigureAwait(false);
                break;
        }
    }

    private static Task Send(ISyncPlayManager groups, ISessionManager sessions, string session, Guid id, SendCommandType what)
    {
        if (Find(groups, id) is not { } g)
        {
            return Task.CompletedTask;
        }

        SendCommand command;
        lock (g)
        {
            var now = DateTime.UtcNow;
            var when = what == SendCommandType.Unpause ? now.AddMilliseconds(400) : now;
            command = new SendCommand(id, g.PlayQueue.GetPlayingItemPlaylistId(), when, what, At(g, true, when), now);
        }

        return sessions.SendSyncPlayCommand(session, command, CancellationToken.None);
    }
}
