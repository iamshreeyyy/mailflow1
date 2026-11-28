FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY worker ./worker
RUN CGO_ENABLED=0 go build -trimpath -o /out/mailflow-worker ./worker

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 mailflow
COPY --from=build /out/mailflow-worker /usr/local/bin/mailflow-worker
USER mailflow
ENTRYPOINT ["/usr/local/bin/mailflow-worker"]
