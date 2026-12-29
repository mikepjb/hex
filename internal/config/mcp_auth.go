package config

import (
	"os"
	"path/filepath"
	"strings"

	"hex/internal/mcp"
)

// MCPTokenCachePath is where a server's OAuth token is kept when the config
// does not say. It sits under the data directory beside the sessions, named
// after the server, because a token is per-install state and not project
// config.
func MCPTokenCachePath(data_dir string, server_name string) string {
	return filepath.Join(data_dir, "mcp", server_name+".json")
}

// MCPOAuthSpec turns one server's oauth block into the credential spec the MCP
// client builds from. It is the only place the mapping exists, so the runtime
// and the sign-in verb cannot drift apart: both resolve the same env vars, the
// same cache path and the same redirect.
//
// A missing client id is the honest error here rather than at first call: an
// unauthenticated server is a config mistake the user can fix immediately.
func MCPOAuthSpec(
	server_name string,
	server MCPServer,
	data_dir string,
	getenv func(string) string,
) (*mcp.OAuthSpec, error) {
	if server.OAuth == nil {
		return nil, nil
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	oauth := server.OAuth
	client_id := strings.TrimSpace(getenv(oauth.ClientIDEnv))
	if client_id == "" {
		return nil, &MissingEnvError{Server: server_name, Env: oauth.ClientIDEnv}
	}
	client_secret := ""
	if oauth.ClientSecretEnv != "" {
		client_secret = strings.TrimSpace(getenv(oauth.ClientSecretEnv))
	}
	cache_path := strings.TrimSpace(oauth.TokenCachePath)
	if cache_path == "" && data_dir != "" {
		cache_path = MCPTokenCachePath(data_dir, server_name)
	}
	return &mcp.OAuthSpec{
		TokenURL:              strings.TrimSpace(oauth.TokenURL),
		AuthorizationEndpoint: strings.TrimSpace(oauth.AuthorizationEndpoint),
		ClientID:              client_id,
		ClientSecret:          client_secret,
		Scopes:                oauth.Scopes,
		Issuer:                strings.TrimSpace(oauth.Issuer),
		RedirectURI:           strings.TrimSpace(oauth.RedirectURI),
		TokenCachePath:        cache_path,
	}, nil
}

// MissingEnvError names the variable a server's auth needs and does not find.
// It is a distinct type so a caller can print the fix — `hex mcp login`, or
// export the variable — rather than a generic "not signed in".
type MissingEnvError struct {
	Server string
	Env    string
}

func (err *MissingEnvError) Error() string {
	return "mcp " + err.Server + ": " + err.Env + " is not set"
}
