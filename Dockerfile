# syntax=docker/dockerfile:1
# ASTRONEER's edge service for the Switch build (0100E63013E60000).
# Plain HTTP on 23560 behind the TLS terminator; health on 23561.
# NEX itself is served by switch-nex (port base 23180); PlayFab by this daemon.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOWORK=off go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/astroneerd ./cmd/astroneerd

FROM gcr.io/distroless/static@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a
COPY --from=build /out/astroneerd /astroneerd
USER nonroot:nonroot
EXPOSE 23560 23561
ENTRYPOINT ["/astroneerd"]
