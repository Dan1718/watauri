package main

import (
	"log"
	"net"
	"net/http"
	"time"
)

var (
	wa    *WAManager
	store *UserDataStore
)

func main() {
	enableLogWriteTiming()
	log.Println("[main] Starting WhatsApp Tauri backend...")

	// Claim the port before opening the databases or connecting a WhatsApp session.
	listener, err := net.Listen("tcp", ":8090")
	if err != nil {
		log.Fatalf("[main] Failed to bind backend: %v", err)
	}

	openSyncLog()
	log.Println("[main] Initializing user data store...")
	store, err = newUserDataStore()
	if err != nil {
		log.Fatalf("[main] Failed to open userdata.db: %v", err)
	}
	startStoreLockTrace()
	log.Println("[main] User data store ready")

	log.Println("[main] Initializing WhatsApp manager...")
	wa, err = newWAManager(store)
	if err != nil {
		log.Fatalf("[main] Failed to create WAManager: %v", err)
	}
	log.Printf("[main] WhatsApp manager ready (status: %s)", wa.GetStatus())

	http.HandleFunc("/health", withCORS(handleHealth))
	http.HandleFunc("/api/messages/search", withCORS(requirePaired(handleMessageSearch)))
	http.HandleFunc("/api/chats", withCORS(requirePaired(handleChats)))
	http.HandleFunc("/api/chats/", withCORS(requirePaired(handleMessages)))
	http.HandleFunc("/api/events", withCORS(requirePaired(handleEvents)))
	http.HandleFunc("/api/profile", withCORS(requirePaired(handleProfile)))
	http.HandleFunc("/api/read-receipts", withCORS(requirePaired(handleReceiptSettings)))
	go wa.sendPendingReads()
	http.HandleFunc("/api/auth/status", withCORS(handleAuthStatus))
	http.HandleFunc("/api/auth/start", withCORS(handleAuthStart))
	http.HandleFunc("/api/auth/logout", withCORS(handleAuthLogout))
	http.HandleFunc("/api/auth/reset", withCORS(handleAuthReset))
	http.HandleFunc("/api/contacts", withCORS(requirePaired(handleContacts)))
	http.HandleFunc("/api/avatars/", withCORS(requirePaired(handleAvatar)))
	http.HandleFunc("/api/media/upload", withCORS(requirePaired(handleAttachmentUpload)))
	http.HandleFunc("/api/media/{messageId}", localMedia(requirePaired(handleAttachmentDownload)))
	log.Println("[main] Registered HTTP handlers")

	log.Printf("[main] Listening on :8090 at %s", time.Now().Format(time.RFC3339))
	log.Fatal(http.Serve(listener, nil))
}
