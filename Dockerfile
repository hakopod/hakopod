# syntax=docker/dockerfile:1.7
FROM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
ENV GOMEMLIMIT=256MiB GOMAXPROCS=2
WORKDIR /src
COPY go.mod go.sum ./
COPY third_party/go-ora-v3 ./third_party/go-ora-v3
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY auth ./auth
COPY internal ./internal
COPY templates ./templates
COPY api ./api
COPY LICENSE NOTICE ./
ARG TARGETOS=linux
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOMAXPROCS=2 go build -p 2 -trimpath -ldflags='-s -w' -o /out/hakopod-server ./cmd/hakopod-server
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOMAXPROCS=2 go build -p 2 -trimpath -ldflags='-s -w' -o /out/hakopod-session-guard ./cmd/hakopod-session-guard

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/hakopod-server /hakopod-server
COPY --from=build /out/hakopod-session-guard /hakopod-session-guard
COPY --from=build /src/LICENSE /src/NOTICE /licenses/hakopod/
COPY --from=build /src/third_party/go-ora-v3/LICENSE /src/third_party/go-ora-v3/HAKOPOD.md /licenses/go-ora/
COPY --from=build /src/templates/LICENSE /src/templates/LICENSE-Dokploy /src/templates/NOTICE /src/templates/THIRD_PARTY_NOTICES.md /licenses/hakopod-templates/
ENV GOMEMLIMIT=192MiB GOMAXPROCS=2 HAKOPOD_LISTEN=0.0.0.0:8080
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/hakopod-server"]
