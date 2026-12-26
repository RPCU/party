{
  pkgs,
  ...
}:
{
  packages = with pkgs; [
    go
    gofumpt
    golines
    dotnet-sdk_10 # jellyfin-bridge
  ];

  # Nothing saved, no login: `go run .` then http://127.0.0.1:8080
  env.PARTY_DEMO = "true";
}
