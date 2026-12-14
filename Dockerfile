# Build context is the parent directory containing all repos.
# Generate agentanycast/proto/gen/go with buf.gen.go.yaml first.
FROM golang:1.25-alpine AS builder

RUN apk add --no-cache git

WORKDIR /src

# Copy proto dependency first.
COPY agentanycast/proto/go.mod agentanycast/proto/go.sum /src/agentanycast/proto/
COPY agentanycast/proto/gen/go/ /src/agentanycast/proto/gen/go/

# Copy node source and download deps.
COPY agentanycast-identity/ /src/agentanycast-identity/
COPY agentanycast-node/go.mod agentanycast-node/go.sum /src/agentanycast-node/
WORKDIR /src/agentanycast-node
RUN go mod download

COPY agentanycast-node/ /src/agentanycast-node/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /agentanycastd ./cmd/agentanycastd

# Runtime stage
FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && addgroup -S agentanycast && adduser -S agentanycast -G agentanycast

COPY --from=builder /agentanycastd /usr/local/bin/agentanycastd

USER agentanycast

EXPOSE 50051/tcp

ENTRYPOINT ["/usr/local/bin/agentanycastd"]
