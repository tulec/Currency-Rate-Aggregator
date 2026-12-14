FROM golang:1.26-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/consumer ./cmd/consumer
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/replay ./cmd/replay

FROM alpine:3.22

WORKDIR /app

COPY --from=build /out/server /app/server
COPY --from=build /out/consumer /app/consumer
COPY --from=build /out/replay /app/replay

EXPOSE 8080

USER nobody:nobody

ENTRYPOINT ["/app/server"]
