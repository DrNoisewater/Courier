# Courier relay — run on your homelab (Portainer stack: see docker-compose.yml)
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /courier .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /courier /courier
VOLUME /data
EXPOSE 47800
ENTRYPOINT ["/courier", "relay", "-data", "/data"]
