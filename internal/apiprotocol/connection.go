package apiprotocol

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
)

type connectionKey struct{}

// WithConnection identifies each accepted connection for http.Server.ConnContext.
// Reusing a TCP source port does not restore the old connection's identity.
func WithConnection(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, connectionKey{}, rand.Text())
}

// ConnectionID falls back to the direct peer (including port) for embedded
// handlers whose HTTP server does not install WithConnection.
func ConnectionID(r *http.Request) string {
	if id, _ := r.Context().Value(connectionKey{}).(string); id != "" {
		return id
	}
	return r.RemoteAddr
}
