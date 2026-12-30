using System.Collections.Concurrent;
using System.Text.Json;
using MediaBrowser.Common.Configuration;
using MediaBrowser.Controller.Entities;
using MediaBrowser.Controller.Library;
using MediaBrowser.Controller.MediaEncoding;
using MediaBrowser.Controller.Session;
using MediaBrowser.Model.Dlna;
using MediaBrowser.Model.Session;
using Microsoft.AspNetCore.Mvc.Controllers;
using Microsoft.AspNetCore.Mvc.Filters;
using Microsoft.Extensions.Logging;

namespace PartyBridge;

/// <summary>
/// What each device can play, as it last said when it started something: no app
/// tells Jellyfin before. With it, the party knows before play whose app would
/// have the film converted, by Jellyfin's own choice. Kept on disk: a restart of
/// Jellyfin forgets nothing.
/// </summary>
public sealed class Profiles(IApplicationPaths paths) : IAsyncActionFilter
{
    private sealed record Known(DeviceProfile Profile, int? MaxBitrate, DateTime At);

    private static readonly ConcurrentDictionary<string, Known> All = new();
    private static readonly object Disk = new();
    private static string? file;

    /// <inheritdoc />
    public async Task OnActionExecutionAsync(ActionExecutingContext context, ActionExecutionDelegate next)
    {
        Load(paths);
        if (context.ActionDescriptor is ControllerActionDescriptor { ActionName: "GetPostedPlaybackInfo" }
            && context.HttpContext.User.FindFirst("Jellyfin-DeviceId")?.Value is { Length: > 0 } device)
        {
            // Jellyfin's own type is in Jellyfin.Api, which plugins don't get.
            foreach (var v in context.ActionArguments.Values)
            {
                if (v?.GetType().GetProperty("DeviceProfile")?.GetValue(v) is DeviceProfile profile)
                {
                    var limit = v.GetType().GetProperty("MaxStreamingBitrate")?.GetValue(v) as int?
                        ?? (context.ActionArguments.TryGetValue("maxStreamingBitrate", out var q) ? q as int? : null)
                        ?? profile.MaxStreamingBitrate;
                    Remember(device, profile, limit);
                }
            }
        }

        await next().ConfigureAwait(false);
    }

    /// <summary>Keeps what a device said it plays.</summary>
    internal static void Remember(string device, DeviceProfile profile, int? maxBitrate)
    {
        var now = new Known(profile, maxBitrate, DateTime.UtcNow);
        var changed = !All.TryGetValue(device, out var old) || old.MaxBitrate != now.MaxBitrate
            || JsonSerializer.Serialize(old.Profile) != JsonSerializer.Serialize(now.Profile);
        All[device] = now;
        if (changed)
        {
            Save();
        }
    }

    private static void Load(IApplicationPaths paths)
    {
        if (file is null)
        {
            Load(Path.Combine(paths.PluginConfigurationsPath, "PartyBridge.profiles.json"));
        }
    }

    /// <summary>Reads what devices said, once, from this file, which then keeps it.</summary>
    internal static void Load(string path)
    {
        if (file is not null)
        {
            return;
        }

        lock (Disk)
        {
            if (file is not null)
            {
                return;
            }

            try
            {
                if (File.Exists(path) && JsonSerializer.Deserialize<Dictionary<string, Known>>(File.ReadAllText(path)) is { } saved)
                {
                    foreach (var (k, v) in saved)
                    {
                        All.TryAdd(k, v);
                    }
                }
            }
            catch (Exception e) when (e is IOException or JsonException)
            {
                // Started over: each device says it again at its next film.
            }

            file = path;
        }
    }

    private static void Save()
    {
        lock (Disk)
        {
            if (file is null)
            {
                return;
            }

            // Only the devices seen in the last half year.
            var keep = All.Where(x => DateTime.UtcNow - x.Value.At < TimeSpan.FromDays(183)).ToDictionary(x => x.Key, x => x.Value);
            var part = file + ".part";
            File.WriteAllText(part, JsonSerializer.Serialize(keep));
            File.Move(part, file, true);
        }
    }

    /// <summary>
    /// Why Jellyfin would convert an item's video for this app, in a few plain
    /// words: empty when it would play it as it is, nothing when the app never said
    /// what it plays.
    /// </summary>
    internal static string? Converts(IApplicationPaths paths, SessionInfo s, BaseItem item, IMediaSourceManager sources, IMediaEncoder encoder, ILogger logger)
    {
        Load(paths);
        return All.ContainsKey(s.DeviceId ?? string.Empty) ? Converts(s.DeviceId!, sources.GetStaticMediaSources(item, true), encoder, logger) : null;
    }

    /// <summary>The same, for a device and the versions of a film.</summary>
    internal static string? Converts(string device, IReadOnlyList<MediaBrowser.Model.Dto.MediaSourceInfo> media, MediaBrowser.Model.Dlna.ITranscoderSupport encoder, ILogger logger)
    {
        if (!All.TryGetValue(device, out var known) || media.Count == 0)
        {
            return null;
        }

        var why = Choose(device, known, media, encoder, logger);
        if (why is not { } w || w.Reasons == 0)
        {
            return string.Empty;
        }

        // Dolby Vision with an HDR10 or SDR layer: Jellyfin keeps the video and only
        // drops Dolby Vision when the app plays that layer, which costs nothing.
        var video = w.Source.MediaStreams?.FirstOrDefault(m => m.Type == MediaBrowser.Model.Entities.MediaStreamType.Video);
        if (w.Reasons.HasFlag(TranscodeReason.VideoRangeTypeNotSupported) && video?.VideoRangeType.ToString() is { } range
            && range.StartsWith("DOVIWith", StringComparison.Ordinal) && !range.Contains("EL", StringComparison.Ordinal))
        {
            var layer = Choose(device, known, media.Select(Layer).ToList(), encoder, logger);
            if (layer is { Reasons: 0 })
            {
                return string.Empty;
            }
        }

        return Words(w.Reasons, w.Source);
    }

    /// <summary>Jellyfin's own choice for this device: the version, and why its video would be converted (0 when it wouldn't).</summary>
    private static (MediaBrowser.Model.Dto.MediaSourceInfo Source, TranscodeReason Reasons)? Choose(string device, Known known, IReadOnlyList<MediaBrowser.Model.Dto.MediaSourceInfo> media, MediaBrowser.Model.Dlna.ITranscoderSupport encoder, ILogger logger)
    {
        var choice = new StreamBuilder(encoder, logger).GetOptimalVideoStream(new MediaOptions
        {
            ItemId = Guid.TryParse(media[0].Id, out var id) ? id : Guid.Empty,
            MediaSources = media.ToArray(),
            Profile = known.Profile,
            DeviceId = device,
            MaxBitrate = known.MaxBitrate,
            AllowVideoStreamCopy = true,
            AllowAudioStreamCopy = true,
        });
        if (choice is null)
        {
            return null;
        }

        var source = media.FirstOrDefault(m => m.Id == choice.MediaSourceId) ?? media[0];
        var reasons = choice.PlayMethod == PlayMethod.Transcode ? choice.TranscodeReasons & Video : 0;
        return (source, reasons);
    }

    /// <summary>A version as its HDR10 or SDR layer alone, without Dolby Vision.</summary>
    private static MediaBrowser.Model.Dto.MediaSourceInfo Layer(MediaBrowser.Model.Dto.MediaSourceInfo m)
    {
        var copy = JsonSerializer.Deserialize<MediaBrowser.Model.Dto.MediaSourceInfo>(JsonSerializer.Serialize(m))!;
        foreach (var v in copy.MediaStreams ?? [])
        {
            if (v.Type == MediaBrowser.Model.Entities.MediaStreamType.Video)
            {
                v.DvVersionMajor = v.DvVersionMinor = v.DvProfile = v.DvLevel = v.RpuPresentFlag = v.ElPresentFlag = v.BlPresentFlag = v.DvBlSignalCompatibilityId = null;
            }
        }

        return copy;
    }

    // The reasons that convert the video itself; the sound alone is cheap.
    private const TranscodeReason Video = TranscodeReason.ContainerBitrateExceedsLimit | TranscodeReason.VideoBitrateNotSupported
        | TranscodeReason.VideoCodecNotSupported | TranscodeReason.VideoCodecTagNotSupported | TranscodeReason.VideoRangeTypeNotSupported
        | TranscodeReason.VideoBitDepthNotSupported | TranscodeReason.VideoResolutionNotSupported | TranscodeReason.VideoProfileNotSupported
        | TranscodeReason.VideoLevelNotSupported | TranscodeReason.VideoFramerateNotSupported | TranscodeReason.InterlacedVideoNotSupported
        | TranscodeReason.RefFramesNotSupported | TranscodeReason.AnamorphicVideoNotSupported | TranscodeReason.UnknownVideoStreamInfo;

    /// <summary>The video reasons, in words; empty when only the sound is converted, which is cheap.</summary>
    internal static string Words(TranscodeReason why, MediaBrowser.Model.Dto.MediaSourceInfo source)
    {
        var video = source.MediaStreams?.FirstOrDefault(m => m.Type == MediaBrowser.Model.Entities.MediaStreamType.Video);
        var codec = (video?.Codec ?? "its").ToUpperInvariant() switch
        {
            "HEVC" => "HEVC",
            "H264" => "H.264",
            "AV1" => "AV1",
            "MPEG2VIDEO" => "MPEG-2",
            "VC1" => "VC-1",
            var c => new string(c.Where(ch => char.IsAsciiLetterOrDigit(ch) || ch is '.' or '-').ToArray()),
        };
        if (why.HasFlag(TranscodeReason.ContainerBitrateExceedsLimit) || why.HasFlag(TranscodeReason.VideoBitrateNotSupported))
        {
            return "a bitrate above its quality setting";
        }

        return why switch
        {
            _ when why.HasFlag(TranscodeReason.VideoCodecNotSupported) || why.HasFlag(TranscodeReason.VideoCodecTagNotSupported) => $"{codec} video",
            _ when why.HasFlag(TranscodeReason.VideoRangeTypeNotSupported) => video?.VideoRangeType.ToString().StartsWith("DOVI", StringComparison.Ordinal) == true ? "Dolby Vision video" : "HDR video",
            _ when why.HasFlag(TranscodeReason.VideoBitDepthNotSupported) => $"10-bit {codec} video",
            _ when why.HasFlag(TranscodeReason.VideoResolutionNotSupported) => "its resolution",
            _ when why.HasFlag(TranscodeReason.VideoProfileNotSupported) || why.HasFlag(TranscodeReason.VideoLevelNotSupported) => $"{codec} video of this kind",
            _ when why.HasFlag(TranscodeReason.VideoFramerateNotSupported) => "its frame rate",
            _ when why.HasFlag(TranscodeReason.InterlacedVideoNotSupported) => "interlaced video",
            _ when why.HasFlag(TranscodeReason.RefFramesNotSupported) || why.HasFlag(TranscodeReason.AnamorphicVideoNotSupported) => $"{codec} video of this kind",
            _ => string.Empty,
        };
    }
}
