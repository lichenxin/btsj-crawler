# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS builder
RUN apk add --no-cache ca-certificates unzip
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go main_test.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath -tags timetzdata -ldflags="-s -w" \
    -o /out/btsj-crawler .
COPY data.db.zip /tmp/data.db.zip
RUN unzip -o /tmp/data.db.zip data.db -d /out && rm -f /tmp/data.db.zip

FROM busybox:1.36
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/btsj-crawler /app/btsj-crawler
COPY --from=builder /out/data.db /app/data.db
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh && mkdir -p /app/output /tmp && chmod 1777 /tmp
EXPOSE 80
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
