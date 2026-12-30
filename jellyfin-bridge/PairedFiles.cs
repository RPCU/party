using MediaBrowser.Controller;
using MediaBrowser.Controller.Plugins;
using MediaBrowser.Model.MediaInfo;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Mvc;
using Microsoft.AspNetCore.Mvc.Filters;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Options;

namespace PartyBridge;

/// <summary>
/// Makes other servers' titles (the MSFP Federation plugin) play in Moonfin. That
/// plugin gives each play an address of its own, /Msfp/File/ and a secret. Moonfin
/// only uses a source's address when the source is remote, and asks Jellyfin for
/// the item without a sign-in otherwise, which fails: "The 'msfp' scheme is not
/// supported". A result filter: it runs after that plugin's action filter.
/// </summary>
public sealed class PairedFiles : IResultFilter
{
    private const string Route = "/Msfp/File/";

    /// <inheritdoc />
    public void OnResultExecuting(ResultExecutingContext context)
    {
        if (context.Result is not ObjectResult { Value: PlaybackInfoResponse answer })
        {
            return;
        }

        var http = context.HttpContext;
        var secure = string.Equals(http.Request.Headers["X-Forwarded-Proto"].ToString(), "https", StringComparison.OrdinalIgnoreCase);
        var moonfin = http.User.FindFirst("Jellyfin-Client")?.Value.StartsWith("Moonfin", StringComparison.OrdinalIgnoreCase) == true;
        foreach (var s in answer.MediaSources ?? [])
        {
            if (!Uri.TryCreate(s.Path, UriKind.Absolute, out var address) || !address.AbsolutePath.Contains(Route, StringComparison.Ordinal))
            {
                continue;
            }

            // Jellyfin doesn't know that the gateway speaks HTTPS: the secret
            // and the film would travel in the clear.
            if (secure && address.Scheme == Uri.UriSchemeHttp && address.IsDefaultPort)
            {
                s.Path = "https" + s.Path[4..];
            }

            if (moonfin && s.SupportsDirectPlay)
            {
                s.IsRemote = true;
            }
        }
    }

    /// <inheritdoc />
    public void OnResultExecuted(ResultExecutedContext context)
    {
    }
}

/// <summary>Adds <see cref="PairedFiles"/> to Jellyfin's API, and the button to its pages.</summary>
public sealed class Registrator : IPluginServiceRegistrator
{
    /// <inheritdoc />
    public void RegisterServices(IServiceCollection serviceCollection, IServerApplicationHost applicationHost) =>
        serviceCollection
            .AddSingleton<IConfigureOptions<MvcOptions>>(new ConfigureOptions<MvcOptions>(o =>
            {
                o.Filters.Add<PairedFiles>();
                o.Filters.Add<Reports>();
                o.Filters.Add<Profiles>();
            }))
            .AddSingleton<IStartupFilter, PageButton>();
}
