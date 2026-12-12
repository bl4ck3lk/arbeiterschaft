FROM golang:1.27-alpine AS setup-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG HOST_OS
ARG HOST_ARCH
RUN CGO_ENABLED=0 GOOS=$HOST_OS GOARCH=$HOST_ARCH go build -trimpath -o /arbeiter ./cmd/arbeiter

FROM scratch AS setup-export
COPY --from=setup-build /arbeiter /arbeiter

FROM node:24-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/out ./internal/ui/dist
RUN CGO_ENABLED=0 go build -trimpath -o /arbeiter ./cmd/arbeiter
RUN mkdir -p /out/key /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /arbeiter /arbeiter
# Named volumes copy this ownership on first use, so the nonroot user can write.
COPY --from=build --chown=65532:65532 /out/key /key
COPY --from=build --chown=65532:65532 /out/data /data
ENTRYPOINT ["/arbeiter"]
CMD ["serve"]
