package secrets

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"mini-control-plane/internal/types"
)

func RandomPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func ForService(service string, spec types.ServiceSpec, password string, endpoint string) *types.Credentials {
	cred := &types.Credentials{Password: password}
	switch service {
	case "redis":
		cred.ConnectionString = fmt.Sprintf("redis://:%s@%s", password, endpoint)
	case "postgres":
		user := spec.Env["POSTGRES_USER"]
		if user == "" {
			user = "tenant"
		}
		db := spec.Env["POSTGRES_DB"]
		if db == "" {
			db = "app"
		}
		cred.Username = user
		cred.Database = db
		cred.ConnectionString = fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", user, password, endpoint, db)
	default:
		if spec.CredentialEnv != "" {
			cred.ConnectionString = endpoint
		}
	}
	return cred
}
