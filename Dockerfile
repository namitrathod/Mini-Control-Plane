FROM golang:1.25-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /mcp ./cmd/mcp

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /mcp /usr/local/bin/mcp
ENV MCP_LISTEN=:8080 MCP_DATA_DIR=/data
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/mcp"]
