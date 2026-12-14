// SPDX-License-Identifier: MPL-2.0

// Command cr1000-pinholes moves a CR1000A or CR1000B router's IPv6 pinholes
// into its current delegated prefix, keeping each address's subnet ID and
// interface ID, once, then exits. The router never moves them itself when
// Verizon delegates another prefix, so a timer runs it every few minutes
// between applies of cr1000_pinholes.
//
// It reads CR1000_URL (https://192.168.1.1 by default) and CR1000_PASSWORD,
// the administrator password, and exits 1 on any failure.
package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/provider"
)

func main() {
	log.SetFlags(0) // journald stamps each line
	url := os.Getenv(provider.EnvURL)
	if url == "" {
		url = provider.DefaultURL
	}
	if !strings.HasPrefix(url, "https://") {
		log.Fatalf("%s must be an HTTPS URL", provider.EnvURL)
	}
	password := os.Getenv(provider.EnvPassword)
	if password == "" {
		log.Fatalf("%s isn't set", provider.EnvPassword)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	moved, err := provider.FollowDelegatedPrefix(ctx, &client.Client{URL: url, Password: password})
	for _, m := range moved {
		log.Printf("moved pinhole %s from %s to %s", m.ID, m.From, m.To)
	}
	if err != nil {
		log.Fatal(err)
	}
	if len(moved) == 0 {
		log.Print("every pinhole is in the delegated prefix")
	}
}
