FROM golang:alpine
WORKDIR /app

# 1. Copy the ledger from the main project folder
COPY go.mod go.sum ./

# 2. Copy specifically the API code
COPY api/ .

# 3. Build and run
RUN go build -o api-service main.go
CMD ["./api-service"]