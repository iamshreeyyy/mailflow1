FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY api ./api
RUN CGO_ENABLED=0 go build -trimpath -o /out/mailflow-api ./api

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 mailflow
COPY --from=build /out/mailflow-api /usr/local/bin/mailflow-api
USER mailflow
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mailflow-api"]
