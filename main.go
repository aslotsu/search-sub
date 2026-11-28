package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/nats-io/nats.go"
	"github.com/typesense/typesense-go/typesense"
)

type Post struct {
	Id            string    `json:"id"`
	UserId        string    `json:"user_id"`
	Username      string    `json:"username"`
	UserPicture   string    `json:"user_picture"`
	UserBio       string    `json:"user_bio"`
	UserProgramme string    `json:"user_programme"`
	UserYear      int32     `json:"user_year"`
	UserCampus    string    `json:"user_campus"`
	Subject       string    `json:"subject"`
	Title         string    `json:"title"`
	Content       string    `json:"content"`
	Images        []string  `json:"images"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type User struct {
	Id          string    `json:"id"`
	Username    string    `json:"username"`
	Name        string    `json:"name"`
	Bio         string    `json:"bio"`
	Picture     string    `json:"picture"`
	School      string    `json:"school"`
	Country     string    `json:"country"`
	Campus      string    `json:"campus"`
	InfoUpdated bool      `json:"info_updated"`
	Program     string    `json:"program"`
	Year        int32     `json:"year"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type SubscriberService struct {
	natsConn    *nats.Conn
	usersClient *typesense.Client
	postsClient *typesense.Client
}

const (
	typesenseMaxAttempts    = 6
	typesenseBaseRetryDelay = time.Second
	typesenseMaxRetryDelay  = 30 * time.Second
)

func writeCredsFileFromEnv() string {
	creds := os.Getenv("NATS_CREDS")
	if creds == "" {
		slog.Error("NATS_CREDS env var is not set")
		os.Exit(1)
	}
	tmpfile, err := os.CreateTemp("", "nats-user-*.creds")
	if err != nil {
		slog.Error("failed to create temp creds file", "error", err)
		os.Exit(1)
	}
	if _, err := tmpfile.Write([]byte(creds)); err != nil {
		slog.Error("failed to write creds file", "error", err)
		os.Exit(1)
	}
	tmpfile.Close()
	return tmpfile.Name()
}

func main() {
	start := time.Now()
	_ = godotenv.Load()

	// Connect to NATS
	credsPath := writeCredsFileFromEnv()
	// Reconnect forever. The defaults give up after 60 attempts (about two
	// minutes) and close the connection for good; a deploy elsewhere that
	// pushes the NATS account over its connection limit would then leave this
	// process running but no longer indexing anything.
	nc, err := nats.Connect(`connect.ngs.global`,
		nats.UserCredentials(credsPath),
		nats.Name("search-sub"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			slog.Warn("NATS disconnected", "error", err)
		}),
		nats.ReconnectHandler(func(_ *nats.Conn) {
			slog.Info("NATS reconnected")
		}),
		nats.ClosedHandler(func(nc *nats.Conn) {
			slog.Error("NATS connection closed for good", "error", nc.LastError())
		}),
	)
	if err != nil {
		slog.Error("failed to connect to NATS", "error", err)
		os.Exit(1)
	}
	defer nc.Drain()
	slog.Info("NATS connected", "elapsed", time.Since(start))

	// Connect to Typesense instances
	usersClient := typesense.NewClient(
		typesense.WithServer("https://users2.linkio.ca"),
		typesense.WithAPIKey(os.Getenv(
			"TYPESENSE_API_KEY",
		)),
	)

	postsClient := typesense.NewClient(
		typesense.WithServer("https://posts2.linkio.ca"), // Adjust as needed
		typesense.WithAPIKey(os.Getenv(
			"TYPESENSE_API_KEY",
		)),
	)

	// Create subscriber service
	service := &SubscriberService{
		natsConn:    nc,
		usersClient: usersClient,
		postsClient: postsClient,
	}

	// Subscribe to all events
	service.setupSubscriptions()

	slog.Info("listening for events on NATS")
	slog.Info("subscribed to subjects", "subjects", []string{"users.created", "users.updated", "users.deleted", "posts.upsert", "posts.deleted"})

	select {} // block forever
}

func (s *SubscriberService) setupSubscriptions() {
	// Users events
	s.subscribeToUserCreated()
	s.subscribeToUserUpdated()
	s.subscribeToUserDeleted()

	// Posts events
	s.subscribeToPostUpsert()
	s.subscribeToPostDeleted()
}

func (s *SubscriberService) subscribeToUserCreated() {
	_, err := s.natsConn.Subscribe("users.created", func(msg *nats.Msg) {
		slog.Info("new user created event received")

		var user User
		if err := json.Unmarshal(msg.Data, &user); err != nil {
			slog.Error("failed to unmarshal user", "error", err)
			return
		}

		document := s.userToDocument(user)

		err := withTypesenseRetry("create user", func() error {
			_, err := s.usersClient.Collection("users").Documents().Create(context.Background(), document)
			return err
		})
		if err != nil {
			slog.Error("failed to create user in Typesense", "error", err)
			return
		}

		slog.Info("created user in search index", "id", user.Id, "name", user.Name)
	})

	if err != nil {
		slog.Error("failed to subscribe to users.created", "error", err)
		os.Exit(1)
	}
}

func (s *SubscriberService) subscribeToUserUpdated() {
	_, err := s.natsConn.Subscribe("users.updated", func(msg *nats.Msg) {
		slog.Info("user updated event received")

		var user User
		if err := json.Unmarshal(msg.Data, &user); err != nil {
			slog.Error("failed to unmarshal user", "error", err)
			return
		}

		document := s.userToDocument(user)

		err := withTypesenseRetry("upsert user", func() error {
			_, err := s.usersClient.Collection("users").Documents().Upsert(context.Background(), document)
			return err
		})
		if err != nil {
			slog.Error("failed to update user in Typesense", "error", err)
			return
		}

		slog.Info("updated user in search index", "id", user.Id, "name", user.Name)
	})

	if err != nil {
		slog.Error("failed to subscribe to users.updated", "error", err)
		os.Exit(1)
	}
}

func (s *SubscriberService) subscribeToUserDeleted() {
	_, err := s.natsConn.Subscribe("users.deleted", func(msg *nats.Msg) {
		slog.Info("user deleted event received")

		// For deletes, we might just get the ID
		var deleteEvent struct {
			Id string `json:"id"`
		}
		if err := json.Unmarshal(msg.Data, &deleteEvent); err != nil {
			slog.Error("failed to unmarshal delete event", "error", err)
			return
		}

		err := withTypesenseRetry("delete user", func() error {
			_, err := s.usersClient.Collection("users").Document(deleteEvent.Id).Delete(context.Background())
			return err
		})
		if err != nil {
			slog.Error("failed to delete user from Typesense", "error", err)
			return
		}

		slog.Info("deleted user from search index", "id", deleteEvent.Id)
	})

	if err != nil {
		slog.Error("failed to subscribe to users.deleted", "error", err)
		os.Exit(1)
	}
}

func (s *SubscriberService) subscribeToPostUpsert() {
	_, err := s.natsConn.Subscribe("posts.upsert", func(msg *nats.Msg) {
		slog.Info("post upsert event received")

		var post Post
		if err := json.Unmarshal(msg.Data, &post); err != nil {
			slog.Error("failed to unmarshal post", "error", err)
			return
		}

		document := s.postToDocument(post)

		err := withTypesenseRetry("upsert post", func() error {
			_, err := s.postsClient.Collection("posts").Documents().Upsert(context.Background(), document)
			return err
		})
		if err != nil {
			slog.Error("failed to upsert post in Typesense", "error", err)
			return
		}

		slog.Info("upserted post in search index", "id", post.Id)
	})

	if err != nil {
		slog.Error("failed to subscribe to posts.upsert", "error", err)
		os.Exit(1)
	}
}

func (s *SubscriberService) subscribeToPostDeleted() {
	_, err := s.natsConn.Subscribe("posts.deleted", func(msg *nats.Msg) {
		slog.Info("post deleted event received")

		var deleteEvent struct {
			Id string `json:"id"`
		}
		if err := json.Unmarshal(msg.Data, &deleteEvent); err != nil {
			slog.Error("failed to unmarshal delete event", "error", err)
			return
		}

		err := withTypesenseRetry("delete post", func() error {
			_, err := s.postsClient.Collection("posts").Document(deleteEvent.Id).Delete(context.Background())
			return err
		})
		if err != nil {
			slog.Error("failed to delete post from Typesense", "error", err)
			return
		}

		slog.Info("deleted post from search index", "id", deleteEvent.Id)
	})

	if err != nil {
		slog.Error("failed to subscribe to posts.deleted", "error", err)
		os.Exit(1)
	}
}

// Helper functions to convert structs to Typesense documents.
//
// A user document never includes the email address: the search index is
// readable through the search API, so an email there is an email exposed to
// other users. The User struct has no Email field, so one is not even decoded
// from the event.
func (s *SubscriberService) userToDocument(user User) map[string]interface{} {
	return map[string]interface{}{
		"id":           user.Id,
		"username":     user.Username,
		"name":         user.Name,
		"bio":          user.Bio,
		"picture":      user.Picture,
		"school":       user.School,
		"country":      user.Country,
		"campus":       user.Campus,
		"info_updated": user.InfoUpdated,
		"program":      user.Program,
		"year":         user.Year,
		"created_at":   user.CreatedAt.Unix(),
		"updated_at":   user.UpdatedAt.Unix(),
	}
}

func (s *SubscriberService) postToDocument(post Post) map[string]interface{} {
	return map[string]interface{}{
		"id":             post.Id,
		"user_id":        post.UserId,
		"user_name":      post.Username,
		"user_picture":   post.UserPicture,
		"user_bio":       post.UserBio,
		"user_programme": post.UserProgramme,
		"user_year":      post.UserYear,
		"user_campus":    post.UserCampus,
		"subject":        post.Subject,
		"title":          post.Title,
		"content":        post.Content,
		"images":         post.Images,
		"created_at":     post.CreatedAt.Unix(),
		"updated_at":     post.UpdatedAt.Unix(),
	}
}

func withTypesenseRetry(operation string, run func() error) error {
	var err error
	for attempt := 1; attempt <= typesenseMaxAttempts; attempt++ {
		err = run()
		if err == nil {
			return nil
		}
		if attempt == typesenseMaxAttempts || !isRetryableTypesenseError(err) {
			return err
		}

		delay := retryDelay(attempt)
		slog.Warn("retrying Typesense operation", "operation", operation, "attempt", attempt, "delay", delay, "error", err)
		time.Sleep(delay)
	}
	return err
}

func retryDelay(attempt int) time.Duration {
	delay := typesenseBaseRetryDelay * time.Duration(1<<(attempt-1))
	if delay > typesenseMaxRetryDelay {
		return typesenseMaxRetryDelay
	}
	return delay
}

func isRetryableTypesenseError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, retryable := range []string{
		"status: 429",
		"status: 502",
		"status: 503",
		"status: 504",
		"connection refused",
		"connection reset",
		"eof",
		"i/o timeout",
		"server misbehaving",
		"temporary",
		"timeout",
	} {
		if strings.Contains(msg, retryable) {
			return true
		}
	}
	return false
}
