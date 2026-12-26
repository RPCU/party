# syntax=docker/dockerfile:1
# Holds the plugin only: an init container copies /plugin into Jellyfin's
# plugins folder.
FROM mcr.microsoft.com/dotnet/sdk:10.0 AS build
WORKDIR /src
COPY . .
RUN dotnet publish -c Release -o /out

FROM docker.io/library/busybox:1.37
COPY --from=build /out/PartyBridge.dll /plugin/PartyBridge.dll
USER 65532:65532
