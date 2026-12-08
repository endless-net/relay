package relaycontrol

import (
	"crypto/mldsa"
	"encoding/base64"
	"testing"
	"time"

	device "github.com/endless-net/relay/api/wire"

	wire "github.com/endless-net/relay/internal/wire"
)

func TestAuthorizationDeadlineIncludesEveryCurrentAuthorityBound(t *testing.T) {
	now := time.Now()
	for _, name := range []string{"trust-freshness", "instance", "credential", "key"} {
		t.Run(name, func(t *testing.T) {
			bundle, err := wire.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(make([]byte, mldsa.MLDSA65PublicKeySize)))
			if err != nil {
				t.Fatal(err)
			}
			credential := device.Credential{DeviceClaims: device.DeviceClaims{KeyID: bundle.ActiveKeyID, ExpiresAt: now.Add(time.Minute)}}
			client := &Client{trustAt: now, leaseExpires: now.Add(30 * time.Second), trustBundle: bundle}
			limit := now.Add(500 * time.Millisecond)
			switch name {
			case "trust-freshness":
				client.trustAt = limit.Add(-10 * time.Second)
			case "instance":
				client.leaseExpires = limit
			case "credential":
				credential.ExpiresAt = now.Add(-time.Second)
				limit = now.Add(10 * time.Second)
			case "key":
				expiry := limit.Add(time.Second)
				client.trustBundle.Keys[0].NotAfter = &expiry
				limit = now.Add(10 * time.Second)
			}
			first := client.AuthorizationDeadline(credential)
			if !first.Equal(limit) {
				t.Fatal("authority deadline omitted bound", name, first, limit)
			}
			if again := client.AuthorizationDeadline(credential); !again.Equal(first) {
				t.Fatal("read restarted authority lifetime")
			}
		})
	}
}
