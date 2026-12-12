package main

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

func TestLaunchURLRequiresHostTokenAndPreservesOwner(t *testing.T) {
	ctx := context.Background()
	svc := &auth.Service{DB: testdb.Pool(t)}
	origin := "http://test.localhost:8081"
	link, err := launchURL(ctx, svc, origin)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	fragment, _ := url.ParseQuery(u.Fragment)
	token := fragment.Get("token")
	if u.Path != "/claim/" || u.RawQuery != "" || token == "" {
		t.Fatalf("invalid claim link: %s", link)
	}
	if _, err := svc.Claim(ctx, "", "correct horse battery"); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("claim without token: %v", err)
	}
	if _, err := svc.Claim(ctx, token, "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(ctx, token, "different password"); err == nil {
		t.Fatal("claim token was reusable")
	}
	link, err = launchURL(ctx, svc, origin)
	if err != nil || link != origin+"/" {
		t.Fatalf("existing owner: %q %v", link, err)
	}
	if _, err := svc.Login(ctx, "correct horse battery", "127.0.0.1"); err != nil {
		t.Fatal("owner password changed:", err)
	}
}
