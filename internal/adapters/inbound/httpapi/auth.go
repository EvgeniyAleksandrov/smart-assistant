package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type Authenticator interface {
	Authenticate(context.Context, string) (domain.Session, error)
}

type actorContextKey struct{}

func ActorMiddleware(authenticator Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r.Header.Get("Authorization"))
			if !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			session, err := authenticator.Authenticate(r.Context(), token)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), actorContextKey{}, session.UserID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func ActorID(ctx context.Context) (int64, bool) {
	actorID, ok := ctx.Value(actorContextKey{}).(int64)
	return actorID, ok
}

func bearerToken(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	return token, true
}
