using System.Globalization;
using System.Net;
using System.Net.Http.Json;
using System.Reflection;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json.Serialization;
using MediaBrowser.Controller.Library;
using MediaBrowser.Controller.Session;
using Microsoft.AspNetCore.Authorization;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.AspNetCore.Mvc;

namespace PartyBridge;

/// <summary>
/// Adds button.js to Jellyfin's web page. Jellyfin has no way for a plugin to do
/// that, so the page is changed on its way out; the files stay as they are.
/// </summary>
public sealed class PageButton : IStartupFilter
{
    /// <summary>RPCU Party's address. Without it there is no button.</summary>
    internal static readonly string Party = (Environment.GetEnvironmentVariable("PARTY_URL") ?? string.Empty).Trim().TrimEnd('/');

    internal static readonly byte[] Script = Read();

    /// <summary>Changes with every start, for a page to notice that it is older than the server.</summary>
    internal static readonly string Boot = Guid.NewGuid().ToString("N");

    private static readonly byte[] Tag = Encoding.UTF8.GetBytes(
        $"<script defer src=\"../PartyBridge/button.js?v={Convert.ToHexString(SHA256.HashData(Script))[..12]}\" data-boot=\"{Boot}\"></script>");

    private static byte[] Read()
    {
        using var from = Assembly.GetExecutingAssembly().GetManifestResourceStream("button.js")!;
        using var to = new MemoryStream();
        from.CopyTo(to);
        return to.ToArray();
    }

    /// <inheritdoc />
    public Action<IApplicationBuilder> Configure(Action<IApplicationBuilder> next) => app =>
    {
        if (Party.Length > 0)
        {
            app.Use(Add);
        }

        next(app);
    };

    private static async Task Add(HttpContext http, RequestDelegate next)
    {
        var path = http.Request.Path.Value ?? string.Empty;
        if (!HttpMethods.IsGet(http.Request.Method)
            || !(path.EndsWith("/web/", StringComparison.OrdinalIgnoreCase) || path.EndsWith("/web/index.html", StringComparison.OrdinalIgnoreCase)))
        {
            await next(http).ConfigureAwait(false);
            return;
        }

        // The whole page, as it is.
        foreach (var h in new[] { "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range" })
        {
            http.Request.Headers.Remove(h);
        }

        var real = http.Response.Body;
        using var page = new MemoryStream();
        http.Response.Body = page;
        try
        {
            await next(http).ConfigureAwait(false);
        }
        finally
        {
            http.Response.Body = real;
        }

        var bytes = page.ToArray();
        var at = http.Response.StatusCode == StatusCodes.Status200OK && http.Response.ContentType?.StartsWith("text/html", StringComparison.OrdinalIgnoreCase) == true
            ? bytes.AsSpan().LastIndexOf("</body>"u8)
            : -1;
        if (at >= 0)
        {
            bytes = [.. bytes.AsSpan(0, at), .. Tag, .. bytes.AsSpan(at)];
            http.Response.Headers.Remove("ETag");
            http.Response.Headers.Remove("Last-Modified");
            http.Response.Headers.CacheControl = "no-cache";
        }

        if (bytes.Length > 0)
        {
            http.Response.ContentLength = bytes.Length;
            await real.WriteAsync(bytes, http.RequestAborted).ConfigureAwait(false);
        }
    }
}

/// <summary>What someone asks for with the button.</summary>
public record Wish(string? Item, string? Party, bool Open, bool Announce, long Starts);

/// <summary>For the button: whoever is signed in to Jellyfin, for themselves only.</summary>
[ApiController]
[ApiExplorerSettings(IgnoreApi = true)]
[Route("PartyBridge")]
public class ButtonController(ISessionManager sessions, IUserManager users) : ControllerBase
{
    private static readonly HttpClient Http = new(new SocketsHttpHandler { AllowAutoRedirect = false, PooledConnectionLifetime = TimeSpan.FromMinutes(5) }) { Timeout = TimeSpan.FromSeconds(15) };

    private static readonly string Key = (Environment.GetEnvironmentVariable("PARTY_BRIDGE_KEY") ?? string.Empty).Trim();

    private sealed record Asked(
        [property: JsonPropertyName("account")] string Account,
        [property: JsonPropertyName("name")] string Name,
        [property: JsonPropertyName("screen")] string Screen,
        [property: JsonPropertyName("session")] string Session,
        [property: JsonPropertyName("item")] string Item,
        [property: JsonPropertyName("party")] string Party,
        [property: JsonPropertyName("open")] bool Open,
        [property: JsonPropertyName("announce")] bool Announce,
        [property: JsonPropertyName("starts")] long Starts);

    /// <summary>The script.</summary>
    [HttpGet("button.js")]
    [AllowAnonymous]
    public ActionResult Script()
    {
        Response.Headers.CacheControl = "public, max-age=31536000, immutable";
        return File(PageButton.Script, "text/javascript; charset=utf-8");
    }

    /// <summary>For an open page to notice that Jellyfin was restarted.</summary>
    [HttpGet("Boot")]
    [AllowAnonymous]
    public ActionResult Boot()
    {
        Response.Headers.CacheControl = "no-store";
        return Content(PageButton.Boot, "text/plain");
    }

    /// <summary>Lists, starts, adds to or joins parties.</summary>
    [HttpPost("Me/{what:regex(^(list|start|add|join)$)}")]
    [Authorize]
    public async Task<ActionResult> Me(string what, [FromBody] Wish wish, CancellationToken stop)
    {
        string Claim(string name) => User.FindFirst("Jellyfin-" + name)?.Value ?? string.Empty;
        if (PageButton.Party.Length == 0 || !Guid.TryParse(Claim("UserId"), out var id) || id == Guid.Empty || users.GetUserById(id) is not { } user)
        {
            return NotFound();
        }

        // The app that asks is the one that joins.
        var app = sessions.Sessions.Where(s => s.UserId == id && s.DeviceId == Claim("DeviceId")).MaxBy(s => s.LastActivityDate);
        var asked = new Asked(id.ToString("N", CultureInfo.InvariantCulture), user.Username, app?.DeviceName ?? Claim("Device"), app?.Id ?? string.Empty, wish.Item ?? string.Empty, wish.Party ?? string.Empty, wish.Open, wish.Announce, wish.Starts);
        using var request = new HttpRequestMessage(HttpMethod.Post, $"{PageButton.Party}/api/app/{what}") { Content = JsonContent.Create(asked) };
        request.Headers.Add("X-Party-Key", Key);
        try
        {
            using var answer = await Http.SendAsync(request, stop).ConfigureAwait(false);
            if (answer.StatusCode is HttpStatusCode.OK or HttpStatusCode.BadRequest or HttpStatusCode.Conflict or HttpStatusCode.TooManyRequests or HttpStatusCode.NotFound
                && answer.Content.Headers.ContentType?.MediaType == "application/json")
            {
                return new ContentResult { StatusCode = (int)answer.StatusCode, ContentType = "application/json", Content = await answer.Content.ReadAsStringAsync(stop).ConfigureAwait(false) };
            }
        }
        catch (Exception e) when (e is HttpRequestException || (e is TaskCanceledException && !stop.IsCancellationRequested))
        {
            // said below
        }

        return StatusCode(StatusCodes.Status502BadGateway, new { error = "RPCU Party didn't answer. Try again." });
    }
}
