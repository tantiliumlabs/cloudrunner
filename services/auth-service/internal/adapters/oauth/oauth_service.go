package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type OAuthService struct {
	googleConfig *oauth2.Config
}

func NewOAuthService() *OAuthService {
	googleConfig := &oauth2.Config{
		ClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		ClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		RedirectURL:  os.Getenv("GOOGLE_REDIRECT_URL"),
		Scopes: []string{
			"https://www.googleapis.com/auth/userinfo.email",
			"https://www.googleapis.com/auth/userinfo.profile",
		},
		Endpoint: google.Endpoint,
	}

	return &OAuthService{
		googleConfig: googleConfig,
	}
}

func (service *OAuthService) GetAuthURL(ctx context.Context, provider, state string) (string, error) {
	switch provider {
	case "google":
		return service.googleConfig.AuthCodeURL(state, oauth2.AccessTypeOffline), nil
	default:
		return "", fmt.Errorf("unsupported OAuth provider: %s", provider)
	}
}

func (service *OAuthService) ExchangeCode(ctx context.Context, provider, code string) (*ports.OAuthTokens, error) {
	switch provider {
	case "google":
		token, err := service.googleConfig.Exchange(ctx, code)
		if err != nil {
			return nil, fmt.Errorf("failed to exchange code: %w", err)
		}

		return &ports.OAuthTokens{
			AccessToken:  token.AccessToken,
			RefreshToken: token.RefreshToken,
			ExpiresIn:    int(time.Until(token.Expiry).Seconds()),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported OAuth provider: %s", provider)
	}
}

func (service *OAuthService) GetUserInfo(ctx context.Context, provider, accessToken string) (*ports.OAuthUserInfo, error) {
	switch provider {
	case "google":
		return service.getGoogleUserInfo(ctx, accessToken)
	default:
		return nil, fmt.Errorf("unsupported OAuth provider: %s", provider)
	}
}

func (service *OAuthService) getGoogleUserInfo(ctx context.Context, accessToken string) (*ports.OAuthUserInfo, error) {
	userInfoURL := "https://www.googleapis.com/oauth2/v2/userinfo"

	httpRequest, err := http.NewRequestWithContext(ctx, "GET", userInfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpRequest.Header.Set("Authorization", "Bearer "+accessToken)

	httpClient := &http.Client{}
	httpResponse, err := httpClient.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("failed to get user info: %w", err)
	}
	defer httpResponse.Body.Close()

	if httpResponse.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(httpResponse.Body)
		return nil, fmt.Errorf("failed to get user info: status %d, body: %s", httpResponse.StatusCode, string(responseBody))
	}

	responseBody, err := io.ReadAll(httpResponse.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var googleUserInfo struct {
		ID      string `json:"id"`
		Email   string `json:"email"`
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}

	if err := json.Unmarshal(responseBody, &googleUserInfo); err != nil {
		return nil, fmt.Errorf("failed to unmarshal user info: %w", err)
	}

	return &ports.OAuthUserInfo{
		ProviderID: googleUserInfo.ID,
		Email:      googleUserInfo.Email,
		Name:       googleUserInfo.Name,
		Picture:    googleUserInfo.Picture,
	}, nil
}
