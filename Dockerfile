# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/RPCU/party/cmd.Version=${VERSION} -X github.com/RPCU/party/cmd.Commit=${COMMIT}" \
      -o /out/party .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/party /party
EXPOSE 8080
ENTRYPOINT ["/party"]
# OpenChoreo cannot set command/args: the default must start the server.
CMD ["serve"]
