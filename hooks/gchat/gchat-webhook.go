package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

type msg struct {
	Text string `json:"text"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("Usage: go run webhook.go <message>")
		return
	}
	host, _ := os.Hostname()
	botName := os.Getenv("GCHAT_BOT_NAME")
	webhookURL := os.Getenv("GCHAT_WEBHOOK_URL")
	if botName == "" || webhookURL == "" {
		fmt.Fprintln(os.Stderr, "Missing GCHAT_BOT_NAME or GCHAT_WEBHOOK_URL")
		os.Exit(1)
	}
	body, _ := json.Marshal(msg{Text: fmt.Sprintf("%s [from %s on %s]", os.Args[1], botName, host)})
	resp, err := http.Post(webhookURL, "application/json; charset=UTF-8", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	fmt.Println(resp.StatusCode)
}
