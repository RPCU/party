using System.ComponentModel.DataAnnotations;
using System.Globalization;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Jellyfin.Data;
using Jellyfin.Data.Enums;
using Jellyfin.Database.Implementations.Enums;
using MediaBrowser.Common.Configuration;
using MediaBrowser.Controller.Entities;
using MediaBrowser.Controller.Entities.Movies;
using MediaBrowser.Controller.Entities.TV;
using MediaBrowser.Controller.Library;
using MediaBrowser.Controller.MediaEncoding;
using MediaBrowser.Controller.Session;
using MediaBrowser.Controller.SyncPlay;
using MediaBrowser.Controller.SyncPlay.PlaybackRequests;
using MediaBrowser.Controller.SyncPlay.Requests;
using MediaBrowser.Model.Entities;
using MediaBrowser.Model.Session;
using MediaBrowser.Model.SyncPlay;
using Microsoft.AspNetCore.Authorization;
using Microsoft.Extensions.Logging;
using Microsoft.AspNetCore.Mvc;
using Microsoft.AspNetCore.Mvc.Filters;

namespace PartyBridge;

/// <summary>Someone's Jellyfin account.</summary>
public record Account(Guid Id, string Name);

/// <summary>Whether an account can still be used, and its name today.</summary>
public record State(string Name, bool Works);

/// <summary>An open app. Told is where it said it was, Age milliseconds ago; Position is Jellyfin's guess for now.</summary>
public record Device(string Id, string App, string Name, Guid? Playing, long? Position, bool Paused, long? Told, long Age, double? Speed = null, string? Converts = null);

/// <summary>A group, with where it is and in what.</summary>
public record Shared(Guid GroupId, GroupStateType State, IReadOnlyList<string> Participants, long? Position, Guid? Item);

/// <summary>Something to watch.</summary>
public record Found(Guid Id, string Type, string Title, string? By, long? Length, int? Year, IReadOnlyList<Video>? Videos = null);

/// <summary>The video of one version of a film, enough for a page to tell whether its browser plays it as it is.</summary>
public record Video(string Codec, string? Profile, int? BitDepth, string Range);

/// <summary>A new group and its first member.</summary>
public record NewGroup([Required] string Session, [Required] string Name);

/// <summary>What Jellyfin remembers of someone and a title.</summary>
public record Memory(long Position, bool Played, int Count, DateTime? Last);

/// <summary>What to do in a group.</summary>
public record GroupCommand([Required] string Do, [Required] string Session, Guid Item, long Position);

/// <summary>An audio track or subtitles.</summary>
public record Track(int Index, string Label, string? Language, string? Title, bool Forced);

/// <summary>What someone hears and reads in an app, and the series it is from. A list is empty when the app can't be told to change it.</summary>
public record Tracks(IReadOnlyList<Track> Audio, IReadOnlyList<Track> Subtitles, int? AudioNow, int? SubtitlesNow, Guid? Show);

/// <summary>A few words for the screen of one app.</summary>
public record Words([Required] string Session, [Required] string Text);

/// <summary>Another track for one app. -1 is no subtitles.</summary>
public record Choice([Required] string Session, [Required] string Kind, int Index);

/// <summary>Lets RPCU Party in, and nobody else: a key of its own, which opens nothing but these routes.</summary>
[AttributeUsage(AttributeTargets.Class)]
public sealed class PartyKeyAttribute : Attribute, IAuthorizationFilter
{
    private static readonly byte[] Key = Encoding.UTF8.GetBytes((Environment.GetEnvironmentVariable("PARTY_BRIDGE_KEY") ?? string.Empty).Trim());

    /// <inheritdoc />
    public void OnAuthorization(AuthorizationFilterContext context)
    {
        var given = Encoding.UTF8.GetBytes(context.HttpContext.Request.Headers["X-Party-Key"].ToString());
        if (Key.Length < 24 || !CryptographicOperations.FixedTimeEquals(SHA256.HashData(given), SHA256.HashData(Key)))
        {
            context.Result = new NotFoundResult();
        }
    }
}

/// <summary>Server to server only. RPCU Party decides who may do what.</summary>
[ApiController]
[AllowAnonymous]
[PartyKey]
[ApiExplorerSettings(IgnoreApi = true)]
[Route("PartyBridge")]
public class BridgeController(ISessionManager sessions, ISyncPlayManager groups, IUserManager users, ILibraryManager library, IUserDataManager memories, IApplicationPaths paths, IMediaSourceManager sources, IMediaEncoder encoder, ILogger<BridgeController> logger) : ControllerBase
{
    // Links made by older versions of the sign-in plugin name its provider, not
    // the issuer: they count for this provider only.
    private static readonly string Provider = (Environment.GetEnvironmentVariable("PARTY_BRIDGE_PROVIDER") ?? string.Empty).Trim();

    private SessionInfo? Find(string id) => sessions.Sessions.FirstOrDefault(s => s.Id == id && s.UserId != Guid.Empty);

    /// <summary>The sign-in linked to an account: Account, the other way round.</summary>
    [HttpGet("Subject")]
    public ActionResult<object> GetSubject([FromQuery, Required] string issuer, [FromQuery, Required] Guid user)
    {
        var file = new FileInfo(Path.Combine(paths.PluginConfigurationsPath, "TwoFactorAuth", "users", user + ".json"));
        try
        {
            using var doc = JsonDocument.Parse(file.Exists ? System.IO.File.ReadAllBytes(file.FullName) : "{}"u8.ToArray());
            if (doc.RootElement.TryGetProperty("SsoLinks", out var links) && links.ValueKind == JsonValueKind.Array
                && links.EnumerateArray().FirstOrDefault(l => Text(l, "Subject").Length > 0 && From(l, issuer)) is { ValueKind: JsonValueKind.Object } link)
            {
                return new { Subject = Text(link, "Subject") };
            }
        }
        catch (Exception e) when (e is JsonException or IOException)
        {
            // being written: the next call reads it
        }

        return NotFound();
    }

    /// <summary>The account linked to a sign-in, as the Jellyfin Security plugin wrote it down.</summary>
    [HttpGet("Account")]
    public ActionResult<Account> GetAccount([FromQuery, Required] string issuer, [FromQuery, Required] string subject)
    {
        var folder = new DirectoryInfo(Path.Combine(paths.PluginConfigurationsPath, "TwoFactorAuth", "users"));
        foreach (var file in folder.Exists ? folder.EnumerateFiles("*.json") : [])
        {
            if (!Guid.TryParse(Path.GetFileNameWithoutExtension(file.Name), out var id))
            {
                continue;
            }

            try
            {
                using var doc = JsonDocument.Parse(System.IO.File.ReadAllBytes(file.FullName));
                if (doc.RootElement.TryGetProperty("SsoLinks", out var links) && links.ValueKind == JsonValueKind.Array
                    && links.EnumerateArray().Any(l => Text(l, "Subject") == subject && From(l, issuer))
                    && users.GetUserById(id) is { } user)
                {
                    return new Account(user.Id, user.Username);
                }
            }
            catch (Exception e) when (e is JsonException or IOException)
            {
                // being written: the next call reads it
            }
        }

        return NotFound();
    }

    private static bool From(JsonElement link, string issuer) => Text(link, "Issuer") is { Length: > 0 } known
        ? known.TrimEnd('/') == issuer.TrimEnd('/')
        : Provider.Length > 0 && Text(link, "ProviderId") == Provider;

    private static string Text(JsonElement e, string name) => e.TryGetProperty(name, out var v) && v.ValueKind == JsonValueKind.String ? v.GetString()! : string.Empty;

    /// <summary>One account. An older bridge answers 404 here, so a deleted account doesn't.</summary>
    [HttpGet("Users/{id:guid}")]
    public State GetState(Guid id) => users.GetUserById(id) is { } user
        ? new State(user.Username, !user.HasPermission(PermissionKind.IsDisabled))
        : new State(string.Empty, false);

    /// <summary>The apps someone has open. With an item: whether Jellyfin would convert its video for each.</summary>
    [HttpGet("Devices")]
    public IEnumerable<Device> Devices([FromQuery, Required] Guid user, [FromQuery] Guid? item)
    {
        var film = item is { } id && id != Guid.Empty ? library.GetItemById(id) : null;
        return sessions.Sessions
            .Where(s => user != Guid.Empty && s.UserId == user && s.SessionControllers.Any(c => c.IsSessionActive))
            .Select(s => (s, Told: Reports.Of(s.Id)))
            .Select(x => new Device(x.s.Id, x.s.Client, x.s.DeviceName, x.s.NowPlayingItem?.Id, x.s.PlayState?.PositionTicks, x.s.PlayState?.IsPaused ?? false, x.Told?.Position, x.Told?.Age ?? 0, Speed(x.s), Converts(x.s, film)))
            .ToList();
    }

    /// <summary>Why Jellyfin would convert a film's video for an app, by what the app last said it plays.</summary>
    private string? Converts(SessionInfo s, BaseItem? film)
    {
        if (film is null)
        {
            return null;
        }

        try
        {
            return Profiles.Converts(paths, s, film, sources, encoder, logger);
        }
        catch (Exception e) when (e is not OperationCanceledException)
        {
            logger.LogInformation(e, "Can't tell whether {App} plays {Item} as it is", s.Client, film.Id);
            return null;
        }
    }

    /// <summary>How fast Jellyfin converts the video an app plays, 1 being real time; nothing when it plays the file as it is.</summary>
    private double? Speed(SessionInfo s)
    {
        if (s.TranscodingInfo is not { IsVideoDirect: false, Framerate: > 0 } t || s.NowPlayingItem is not { } item)
        {
            return null;
        }

        var streams = item.MediaStreams ?? library.GetItemById(item.Id)?.GetMediaStreams() ?? [];
        var video = streams.FirstOrDefault(m => m.Type == MediaStreamType.Video);
        var fps = video?.RealFrameRate ?? video?.AverageFrameRate;
        return fps is > 0 ? Math.Round(t.Framerate.Value / fps.Value, 2) : null;
    }

    /// <summary>The tracks of what an app plays.</summary>
    [HttpGet("Tracks")]
    public ActionResult<Tracks> GetTracks([FromQuery, Required] string session)
    {
        if (Find(session) is not { NowPlayingItem: { } item } s)
        {
            return NotFound();
        }

        var streams = item.MediaStreams ?? library.GetItemById(item.Id)?.GetMediaStreams() ?? [];
        IReadOnlyList<Track> List(MediaStreamType type, GeneralCommandType command) => s.SupportedCommands.Contains(command)
            ? [.. streams.Where(x => x.Type == type).Select(x => new Track(x.Index, x.DisplayTitle ?? x.Language ?? $"Track {x.Index}", x.Language, x.Title, x.IsForced))]
            : [];
        return new Tracks(
            List(MediaStreamType.Audio, GeneralCommandType.SetAudioStreamIndex),
            List(MediaStreamType.Subtitle, GeneralCommandType.SetSubtitleStreamIndex),
            s.PlayState?.AudioStreamIndex,
            s.PlayState?.SubtitleStreamIndex,
            item.SeriesId);
    }

    /// <summary>Changes a track in one app.</summary>
    [HttpPost("Tracks")]
    public async Task<ActionResult> SetTrack([FromBody] Choice body)
    {
        if (Find(body.Session) is not { NowPlayingItem: not null } s || body.Kind is not ("audio" or "subtitles"))
        {
            return NotFound();
        }

        var command = new GeneralCommand { Name = body.Kind == "audio" ? GeneralCommandType.SetAudioStreamIndex : GeneralCommandType.SetSubtitleStreamIndex };
        command.Arguments["Index"] = body.Index.ToString(CultureInfo.InvariantCulture);
        await sessions.SendGeneralCommand(string.Empty, s.Id, command, CancellationToken.None).ConfigureAwait(false);
        return NoContent();
    }

    /// <summary>Shows a few words in an app, for a moment.</summary>
    [HttpPost("Say")]
    public async Task<ActionResult> Say([FromBody] Words body)
    {
        if (Find(body.Session) is not { } s || !s.SupportedCommands.Contains(GeneralCommandType.DisplayMessage))
        {
            return NotFound();
        }

        var command = new GeneralCommand { Name = GeneralCommandType.DisplayMessage };
        command.Arguments["Text"] = body.Text;
        command.Arguments["TimeoutMs"] = "2500";
        await sessions.SendGeneralCommand(string.Empty, s.Id, command, CancellationToken.None).ConfigureAwait(false);
        return NoContent();
    }

    /// <summary>How far someone is in a title. A test of their player gives it back after.</summary>
    [HttpGet("Memory")]
    public ActionResult<Memory> GetMemory([FromQuery, Required] Guid user, [FromQuery, Required] Guid item)
        => users.GetUserById(user) is { } u && library.GetItemById(item) is { } i && i.IsVisibleStandalone(u) && memories.GetUserData(u, i) is { } d
            ? new Memory(d.PlaybackPositionTicks, d.Played, d.PlayCount, d.LastPlayedDate)
            : NotFound();

    /// <summary>Gives it back.</summary>
    [HttpPost("Memory")]
    public ActionResult SetMemory([FromQuery, Required] Guid user, [FromQuery, Required] Guid item, [FromBody] Memory body)
    {
        if (users.GetUserById(user) is not { } u || library.GetItemById(item) is not { } i || !i.IsVisibleStandalone(u) || memories.GetUserData(u, i) is not { } d)
        {
            return NotFound();
        }

        (d.PlaybackPositionTicks, d.Played, d.PlayCount, d.LastPlayedDate) = (body.Position, body.Played, body.Count, body.Last);
        memories.SaveUserData(u, i, d, UserDataSaveReason.UpdateUserData, CancellationToken.None);
        return NoContent();
    }

    /// <summary>Films and series someone may watch, the episodes of one series, or one item.</summary>
    [HttpGet("Items")]
    public ActionResult<IEnumerable<Found>> Items([FromQuery, Required] Guid user, [FromQuery] string? search, [FromQuery] Guid series, [FromQuery] Guid item)
    {
        if (users.GetUserById(user) is not { } u)
        {
            return NotFound();
        }

        // A search looks in the user's libraries only, but a query by id looks in all.
        var named = series != Guid.Empty ? series : item;
        if (named != Guid.Empty && library.GetItemById(named)?.IsVisibleStandalone(u) != true)
        {
            return Ok(Array.Empty<Found>());
        }

        var query = new InternalItemsQuery(u) { Recursive = true, IsVirtualItem = false };
        if (series != Guid.Empty)
        {
            query.IncludeItemTypes = [BaseItemKind.Episode];
            query.AncestorIds = [series];
            query.Limit = 2000;
        }
        else if (item != Guid.Empty)
        {
            query.IncludeItemTypes = [BaseItemKind.Movie, BaseItemKind.Episode];
            query.ItemIds = [item];
        }
        else if (!string.IsNullOrWhiteSpace(search))
        {
            query.IncludeItemTypes = [BaseItemKind.Movie, BaseItemKind.Series];
            query.SearchTerm = search;
            query.Limit = 12;
        }
        else
        {
            return BadRequest();
        }

        IEnumerable<BaseItem> found = library.GetItemList(query);
        if (series != Guid.Empty)
        {
            found = found.OrderBy(i => i.ParentIndexNumber ?? 999).ThenBy(i => i.IndexNumber ?? 999);
        }

        return Ok(found.Select(i => i is Episode e
            ? new Found(i.Id, "Episode", $"S{e.ParentIndexNumber ?? 0:00}E{e.IndexNumber ?? 0:00} {e.Name}", e.SeriesName, i.RunTimeTicks, i.ProductionYear, Videos(i))
            : new Found(i.Id, i.GetType().Name, i.Name, null, i.RunTimeTicks, i.ProductionYear, Videos(i))));
    }

    /// <summary>The video of each version of a film or an episode.</summary>
    private static List<Video>? Videos(BaseItem i)
    {
        if (i is not (Movie or Episode) || i is not IHasMediaSources h)
        {
            return null;
        }

        var all = h.GetMediaSources(false)
            .Select(s => s.MediaStreams?.FirstOrDefault(m => m.Type == MediaStreamType.Video))
            .OfType<MediaStream>()
            .Select(m => new Video(m.Codec ?? string.Empty, m.Profile, m.BitDepth, m.VideoRangeType.ToString()))
            .ToList();
        return all.Count > 0 ? all : null;
    }

    /// <summary>Makes a group.</summary>
    [HttpPost("Groups")]
    public ActionResult<object> Create([FromBody] NewGroup body)
    {
        if (Find(body.Session) is not { } session)
        {
            return NotFound();
        }

        var made = groups.NewGroup(session, new NewGroupRequest(body.Name), CancellationToken.None);
        if (made is not null)
        {
            Stand.Start(groups, sessions, session, made.GroupId);
        }

        return Ok(made);
    }

    /// <summary>The group as one of its members sees it.</summary>
    [HttpGet("Groups/{id:guid}")]
    public ActionResult<Shared> Get(Guid id, [FromQuery, Required] string session)
    {
        if (Find(session) is not { } s || groups.GetGroup(s, id) is not { } info)
        {
            return NotFound();
        }

        var now = Clock.Now(groups, id, info.State == GroupStateType.Playing);
        return new Shared(info.GroupId, info.State, info.Participants, now?.Position, now?.Item);
    }

    // Jellyfin's web player turns a lone episode into the rest of its series, then
    // fails because the group has only one. With another episode behind it, it
    // plays what it is given. RPCU Party changes the media before that one starts.
    private Guid[] Playlist(Guid item)
    {
        if (library.GetItemById(item) is not Episode { SeriesId: var series } || series == Guid.Empty)
        {
            return [item];
        }

        var all = library.GetItemList(new InternalItemsQuery { Recursive = true, IsVirtualItem = false, IncludeItemTypes = [BaseItemKind.Episode], AncestorIds = [series], Limit = 2000 })
            .OrderBy(i => i.ParentIndexNumber ?? 999).ThenBy(i => i.IndexNumber ?? 999).Select(i => i.Id).ToList();
        var after = all.SkipWhile(i => i != item).Skip(1).Concat(all).FirstOrDefault(i => i != item);
        return after == Guid.Empty ? [item] : [item, after];
    }

    /// <summary>Joins, leaves or controls. The session is the one it is done for, or as.</summary>
    [HttpPost("Groups/{id:guid}")]
    public async Task<ActionResult> Do(Guid id, [FromBody] GroupCommand body)
    {
        if (Find(body.Session) is not { } s)
        {
            return NotFound();
        }

        IGroupPlaybackRequest? request = null;
        switch (body.Do)
        {
            case "join":
                groups.JoinGroup(s, new JoinGroupRequest(id), CancellationToken.None);
                Stand.Start(groups, sessions, s, id);
                break;
            case "leave":
                await Stand.Leave(groups, sessions, s, id).ConfigureAwait(false);
                groups.LeaveGroup(s, new LeaveGroupRequest(), CancellationToken.None);
                break;
            case "close":
                if (groups.GetGroup(s, id) is not { } mine || !mine.Participants.Contains(s.UserName))
                {
                    return NotFound();
                }

                if (Stand.Help(s.Id, body.Do))
                {
                    break;
                }

                _ = Clock.Close(groups, sessions, s.Id, id);
                break;
            case "nudge" or "reopen":
                if (groups.GetGroup(s, id) is not { } g || !g.Participants.Contains(s.UserName)
                    || !(g.State == GroupStateType.Playing || (g.State == GroupStateType.Paused && body.Do == "reopen")))
                {
                    return NotFound();
                }

                if (Stand.Help(s.Id, body.Do))
                {
                    break;
                }

                _ = body.Do == "nudge" ? Clock.Nudge(groups, sessions, s.Id, id) : Clock.Reopen(groups, sessions, s, id);
                break;
            case "rejoin":
                if (groups.GetGroup(s, id) is not { } joined || !joined.Participants.Contains(s.UserName))
                {
                    return NotFound();
                }

                _ = Clock.Rejoin(groups, sessions, s, joined);
                break;
            case "play":
                Clock.Wait(groups, s, id);
                request = new PlayGroupRequest(Playlist(body.Item), 0, body.Position);
                break;
            case "pause": request = new PauseGroupRequest(); break;
            case "resume": request = new UnpauseGroupRequest(); break;
            case "seek": request = new SeekGroupRequest(body.Position); break;
            default: return BadRequest();
        }

        if (request is not null)
        {
            groups.HandleRequest(s, request, CancellationToken.None);
        }

        return NoContent();
    }
}
