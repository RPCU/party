using MediaBrowser.Common.Configuration;
using MediaBrowser.Common.Plugins;
using MediaBrowser.Model.Plugins;
using MediaBrowser.Model.Serialization;

namespace PartyBridge;

/// <summary>Nothing to set.</summary>
public class Configuration : BasePluginConfiguration;

/// <summary>Lets RPCU Party put people's open Jellyfin apps in a SyncPlay group.</summary>
public class Plugin(IApplicationPaths paths, IXmlSerializer xml) : BasePlugin<Configuration>(paths, xml)
{
    /// <inheritdoc />
    public override string Name => "RPCU Party Bridge";

    /// <inheritdoc />
    public override Guid Id => new("6f2b7f0e-6a55-4d0c-9d6e-2f6a0f5c7b11");
}
