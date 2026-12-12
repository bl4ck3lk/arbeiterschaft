package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
	"github.com/bl4ck3lk/arbeiterschaft/internal/install"
	"github.com/jackc/pgx/v5/pgxpool"
)

// browserURL runs inside the app container. Only a host command can issue the
// claim token; no public HTTP route exposes it. Fragments stay out of HTTP logs.
func browserURL() error {
	origin := os.Getenv("APP_PUBLIC_ORIGIN")
	if err := install.ValidateOrigin(origin); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8080/healthz", nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("app did not become ready within 90 seconds")
		case <-time.After(time.Second):
		}
	}
	u, err := dbURL()
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		return err
	}
	defer pool.Close()
	url, err := launchURL(ctx, &auth.Service{DB: pool}, origin)
	if err == nil {
		fmt.Println(url)
	}
	return err
}

func launchURL(ctx context.Context, svc *auth.Service, origin string) (string, error) {
	claimed, err := svc.Claimed(ctx)
	if err != nil {
		return "", err
	}
	if claimed {
		return origin + "/", nil
	}
	token, err := svc.IssueToken(ctx, "claim")
	if errors.Is(err, auth.ErrAlreadyOwned) {
		return origin + "/", nil
	}
	if err != nil {
		return "", err
	}
	return origin + "/claim/#token=" + token, nil
}
