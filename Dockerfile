# Naija Stream backend — Render deployment image.
# Multi-stage: build a static Go binary, run it as a non-root user.
# Render injects PORT; the server reads it (default 8080 locally).

FROM golang:1.23-alpine AS build
WORKDIR /src

# Dependencies first so code changes don't re-download modules.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates \
 && addgroup -S app && adduser -S app -G app
WORKDIR /app
COPY --from=build /out/server ./server
USER app

# Render sets PORT at runtime; EXPOSE is documentation only.
EXPOSE 8080
CMD ["./server"]
