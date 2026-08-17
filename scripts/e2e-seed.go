package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/rookerylabs/rookery/internal/userstore"
)

func main() {
	dir := os.Getenv("ROOKERY_DATA_DIR")
	if dir == "" {
		log.Fatal("ROOKERY_DATA_DIR not set")
	}
	store, err := userstore.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		log.Fatal(err)
	}
	if !store.Empty() {
		return
	}
	err = store.CreateWithProfile(userstore.User{
		Name:               "admin",
		Email:              "e2e@test.local",
		Role:               userstore.RoleAdmin,
		MustChangePassword: false,
		MustSetEmail:       false,
	}, "e2e-test-pass")
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("e2e seed: created onboarded admin")
}
