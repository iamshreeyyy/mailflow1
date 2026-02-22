FROM golang:alpine
WORKDIR /app

# 1. Copy the ledger
COPY go.mod go.sum ./

# 2. Copy specifically the Worker code
COPY worker/ .

# 3. Build and run
RUN go build -o worker-service main.go
CMD ["./worker-service"]