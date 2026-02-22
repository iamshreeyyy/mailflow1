package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/smtp"
	"time"

	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

type EmailRequest struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func main() {
	rdb := redis.NewClient(&redis.Options{
		Addr: "redis:6379", 
	})

	fmt.Println(" The Chef (Worker) is ready and waiting for orders...")

	for {
		// Wait for an order from Redis
		result, err := rdb.BRPop(ctx, 0, "email_queue").Result()
		if err != nil {
			fmt.Println("Error reading from queue:", err)
			time.Sleep(1 * time.Second)
			continue
		}

		orderData := result[1]
		var requestData EmailRequest
		json.Unmarshal([]byte(orderData), &requestData)

		fmt.Printf("\n--- NEW ORDER RECEIVED ---\n")
		fmt.Printf("Preparing email for: %s\n", requestData.To)

		// 1. Hand the email to the SMTP function
		err = sendEmail(requestData.To, requestData.Subject, requestData.Body)
		
		if err != nil {
			fmt.Println("Failed to send email:", err)
		} else {
			fmt.Println(" Email successfully sent via SMTP!")
		}
		fmt.Println("-----------------------------")
	}
}

// 2. The Delivery Driver Function
func sendEmail(to string, subject string, body string) error {
	smtpHost := "smtp" // <-- CHANGED THIS LINE FROM "localhost"
	smtpPort := "1025"
	
	// We have to format the email perfectly so the server understands it
	message := []byte("To: " + to + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"\r\n" +
		body + "\r\n")

	// 3. Send it! 
	// We use "nil" for the password because our local testing server doesn't need one.
	err := smtp.SendMail(smtpHost+":"+smtpPort, nil, "hello@mailflow.com", []string{to}, message)
	
	return err
}