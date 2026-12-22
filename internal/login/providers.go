package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
)

type Identity struct {
	// ProviderUserID is the provider's stable id of the account (not the email).
	ProviderUserID string
	Email          string
	// Name and AvatarURL are what the panel shows for the account; either may be empty.
	Name      string
	AvatarURL string
}

// Provider is an upstream OAuth 2.0 login provider. Tests build one against a fake server.
type Provider struct {
	// Name appears in the URLs (/login/{name}, /auth/callback/{name}).
	Name string
	// Label is shown on the login page.
	Label string
	// AvatarHost is the origin serving the avatars of Identity.AvatarURL ("https://host", where the
	// host may start with "*."), for the content security policy of the pages that show them.
	AvatarHost string
	// OAuth2 holds the client credentials, endpoint and scopes. RedirectURL is filled by New when
	// empty.
	OAuth2 oauth2.Config
	// FetchIdentity reads the account with client, which carries the user's access token.
	FetchIdentity func(ctx context.Context, client *http.Client) (Identity, error)
}

func GitHub(clientID, clientSecret string) Provider {
	const apiURL = "https://api.github.com"
	return Provider{
		Name:       "github",
		Label:      "GitHub",
		AvatarHost: "https://avatars.githubusercontent.com",
		OAuth2: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoints.GitHub,
			Scopes:       []string{"read:user", "user:email"},
		},
		FetchIdentity: func(ctx context.Context, c *http.Client) (Identity, error) {
			var u struct {
				ID        int64  `json:"id"`
				Email     string `json:"email"`
				Login     string `json:"login"`
				Name      string `json:"name"`
				AvatarURL string `json:"avatar_url"`
			}
			if err := getJSON(ctx, c, apiURL+"/user", &u); err != nil {
				return Identity{}, err
			}
			if u.ID == 0 {
				return Identity{}, errors.New("login: github user without id")
			}
			id := Identity{ProviderUserID: strconv.FormatInt(u.ID, 10), Email: u.Email, Name: u.Name, AvatarURL: u.AvatarURL}
			if id.Name == "" {
				id.Name = u.Login
			}
			if id.Email == "" {
				// The public profile hides the email; the primary verified one is in /user/emails.
				var emails []struct {
					Email    string `json:"email"`
					Primary  bool   `json:"primary"`
					Verified bool   `json:"verified"`
				}
				if err := getJSON(ctx, c, apiURL+"/user/emails", &emails); err == nil {
					for _, e := range emails {
						if e.Primary && e.Verified {
							id.Email = e.Email
						}
					}
				}
			}
			return id, nil
		},
	}
}

func Google(clientID, clientSecret string) Provider {
	const userinfoURL = "https://openidconnect.googleapis.com/v1/userinfo"
	return Provider{
		Name:       "google",
		Label:      "Google",
		AvatarHost: "https://*.googleusercontent.com",
		OAuth2: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoints.Google,
			Scopes:       []string{"openid", "email", "profile"},
		},
		FetchIdentity: func(ctx context.Context, c *http.Client) (Identity, error) {
			var u struct {
				Sub           string `json:"sub"`
				Email         string `json:"email"`
				EmailVerified bool   `json:"email_verified"`
				Name          string `json:"name"`
				Picture       string `json:"picture"`
			}
			if err := getJSON(ctx, c, userinfoURL, &u); err != nil {
				return Identity{}, err
			}
			if u.Sub == "" {
				return Identity{}, errors.New("login: google user without sub")
			}
			id := Identity{ProviderUserID: u.Sub, Name: u.Name, AvatarURL: u.Picture}
			if u.EmailVerified {
				id.Email = u.Email
			}
			return id, nil
		},
	}
}

func getJSON(ctx context.Context, c *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("login: %s answered %d", req.URL.Host, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}
