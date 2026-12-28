using System.Collections;
using System.Collections.Concurrent;
using System.Reflection;
using MediaBrowser.Controller.Library;
using MediaBrowser.Controller.Session;
using MediaBrowser.Controller.SyncPlay;
using MediaBrowser.Model.SyncPlay;
using Microsoft.Extensions.Hosting;

namespace PartyBridge;

/// <summary>
/// Where each app said it was, and when. Jellyfin moves an app's position on by
/// itself between two reports, so a frozen app looks like it plays.
/// </summary>
public sealed class Reports(ISessionManager sessions) : IHostedService
{
    private static readonly ConcurrentDictionary<string, (long Position, DateTime At)> Last = new();

    /// <summary>What an app last said of itself, if it is recent.</summary>
    internal static (long Position, long Age)? Of(string session)
        => Last.TryGetValue(session, out var r) && DateTime.UtcNow - r.At is { TotalMinutes: < 2 } age ? (r.Position, (long)age.TotalMilliseconds) : null;

    /// <inheritdoc />
    public Task StartAsync(CancellationToken cancellationToken)
    {
        sessions.PlaybackStart += Forget;
        sessions.PlaybackProgress += Note;
        sessions.PlaybackStopped += Stopped;
        return Task.CompletedTask;
    }

    /// <inheritdoc />
    public Task StopAsync(CancellationToken cancellationToken)
    {
        sessions.PlaybackStart -= Forget;
        sessions.PlaybackProgress -= Note;
        sessions.PlaybackStopped -= Stopped;
        return Task.CompletedTask;
    }

    private static void Note(object? from, PlaybackProgressEventArgs e)
    {
        if (!e.IsAutomated && e.Session?.Id is { } id && e.PlaybackPositionTicks is { } position)
        {
            Last[id] = (position, DateTime.UtcNow);
        }
    }

    private static void Forget(object? from, PlaybackProgressEventArgs e)
    {
        if (e.Session?.Id is { } id)
        {
            Last.TryRemove(id, out _);
        }
    }

    private static void Stopped(object? from, PlaybackStopEventArgs e) => Forget(from, e);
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

    /// <summary>Puts one app back where its playing group is. The others notice nothing.</summary>
    internal static async Task Nudge(ISyncPlayManager groups, ISessionManager sessions, string session, Guid id, bool again)
    {
        if (again) // it thinks that it plays: "play" alone does nothing
        {
            await Send(SendCommandType.Pause).ConfigureAwait(false);
            await Task.Delay(1500).ConfigureAwait(false);
        }

        await Send(SendCommandType.Unpause).ConfigureAwait(false);

        Task Send(SendCommandType what)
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
}
