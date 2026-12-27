# syntax=docker/dockerfile:1
# Holds the plugin only: an init container copies /plugin into Jellyfin's
# plugins folder. /plugin is for the version in PartyBridge.csproj, /plugin-10.11
# for Jellyfin 10.11.
FROM mcr.microsoft.com/dotnet/sdk:10.0 AS build
WORKDIR /src
COPY . .
RUN dotnet publish -c Release -o /out && rm -rf bin obj \
  && dotnet publish -c Release -p:JellyfinVersion=10.11.11 -o /out-10.11

FROM docker.io/library/busybox:1.37
COPY --from=build /out/PartyBridge.dll /plugin/PartyBridge.dll
COPY --from=build /out-10.11/PartyBridge.dll /plugin-10.11/PartyBridge.dll
USER 65532:65532
