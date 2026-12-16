# syntax=docker/dockerfile:1

# The Go stage runs on the builder's own platform and cross-compiles, so no emulation is needed for any of the images.
FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
# GOARM is the 7 of linux/arm/v7, and empty for the others. -trimpath and -ldflags as the documented build; the
# default.pgo next to main.go, where there is one, is picked up by go build by itself. The standard library alone:
# nothing to download.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags='-s -w' -o /out/sodeck . \
 && mkdir /out/data

# Nothing but the program, the certificates it needs for HTTPS (radio stations, covers, Spotify), and an empty data
# folder for the user it runs as, and for that user alone: COPY makes the folder anew, so --chmod gives its mode. The
# pages, the icons and the time zones are in the program.
FROM scratch
ARG VERSION=dev
ARG REVISION=
ARG CREATED=
LABEL org.opencontainers.image.title="SoDeck" \
      org.opencontainers.image.description="A web player for Sonos rooms in one binary: your rooms, your UPnP music servers, Sonos favorites and Spotify, as an installable web app" \
      org.opencontainers.image.source="https://github.com/Stouthart/SoDeck" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION" \
      org.opencontainers.image.created="$CREATED"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 --chmod=700 /out/data /data
COPY --from=build /out/sodeck /sodeck
USER 65532:65532
WORKDIR /data
VOLUME /data
EXPOSE 8788
# The data folder is the volume; options after the image's name come after these, and a later -data wins.
ENTRYPOINT ["/sodeck", "-data", "/data"]
