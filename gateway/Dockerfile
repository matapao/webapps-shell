# The gateway for remote devices (webapps-shell gateway), built from this repository: fly deploy from its top
# folder with --config gateway/fly.toml --dockerfile gateway/Dockerfile.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags=-s -o /webapps-shell .

FROM alpine:3.22
COPY --from=build /webapps-shell /usr/local/bin/webapps-shell
USER nobody
ENTRYPOINT ["webapps-shell", "gateway"]
