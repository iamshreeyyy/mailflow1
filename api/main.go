package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/redis/go-redis/v9"
)

// We need a "context" to tell Redis how long to wait before giving up on a task
var ctx = context.Background()

type EmailRequest struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func main() {
	// 1. Connect to our Docker Redis Ticket Rail
	// Connect to our Docker Redis server
	rdb := redis.NewClient(&redis.Options{
		Addr: "redis:6379", // 
	})

	http.HandleFunc("/send-email", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Please submit a POST request.", http.StatusMethodNotAllowed)
			return
		}

		var requestData EmailRequest
		if err := json.NewDecoder(r.Body).Decode(&requestData); err != nil {
			http.Error(w, "Invalid order form format.", http.StatusBadRequest)
			return
		}

		// 2. Package the order back up into a neat JSON string
		orderData, _ := json.Marshal(requestData)

		// 3. Slide the ticket onto the Redis rail!
		// "LPush" means "Left Push" - it shoves the order into a list called "email_queue"
		err := rdb.LPush(ctx, "email_queue", orderData).Err()
		
		if err != nil {
			http.Error(w, "The ticket rail is broken!", http.StatusInternalServerError)
			return
		}

		fmt.Printf("Order placed in queue for: %s\n", requestData.To)
		fmt.Fprintf(w, "Success! Your email to %s is queued.", requestData.To)
	})

	fmt.Println("The MailFlow API is running on http://localhost:8080")
	http.ListenAndServe(":8080", nil)
}