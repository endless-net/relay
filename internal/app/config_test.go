package app

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{Role: "relay", DeviceIssuer: "https://control.example", PublicEndpoint: "relay.example:9443", Listen: "127.0.0.1:9443", MeshListen: "127.0.0.1:9444", HTTP: "127.0.0.1:9190", ID: "r", MeshAddress: "127.0.0.1:9444", Coordinator: "127.0.0.1:9445", Certificate: "server.pem", Key: "server.key", WorkloadAPI: "unix:///tmp/workload.sock"}
}

func TestConfigRejectsUnsafeBoundaries(t *testing.T) {
	for _, edit := range []func(*Config){func(c *Config) { c.HTTP = "0.0.0.0:9190" }, func(c *Config) { c.ID = "a/b" }, func(c *Config) { c.WorkloadAPI = "http://localhost" }, func(c *Config) { c.OTel = "http://telemetry" }, func(c *Config) { c.Key = "" }, func(c *Config) { c.Listen = c.MeshListen }, func(c *Config) { c.Role = "unknown" }} {
		c := validConfig()
		edit(&c)
		if c.Validate() == nil {
			t.Fatal("unsafe config accepted")
		}
	}
	c := validConfig()
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	c.Role = "relay-coordinator"
	c.ControlListen = "127.0.0.1:9445"
	c.Upstream = "https://coordinator:443"
	c.DSN = "postgres://fixture"
	c.DatabaseIdentity = "spiffe://endlessnet.ru/service/relay-store"
	for _, suffix := range []string{"/readyz", "/", "?", "?token=x", "#fragment"} {
		bad := c
		bad.Upstream += suffix
		if bad.Validate() == nil {
			t.Fatal("non-origin accepted", suffix)
		}
	}
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
}

func TestFxFailedMandatoryStartupIsBounded(t *testing.T) {
	c := validConfig()
	c.HTTP = "0.0.0.0:9190"
	a := App(c)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := a.Start(ctx); e == nil {
		t.Fatal("invalid mandatory config started")
	}
	_ = a.Stop(ctx)
}

func TestLogBoundaryDropsSecretsAndBoundsQueue(t *testing.T) {
	telemetry := &telemetry{queue: make(chan event, 1)}
	h := safeHandler{t: telemetry}
	record := slog.NewRecord(time.Now(), slog.LevelError, "credential-private-token", 0)
	record.AddAttrs(slog.String("payload", "private"))
	if e := h.Handle(context.Background(), record); e != nil {
		t.Fatal(e)
	}
	item := <-telemetry.queue
	if strings.Contains(item.name, "private") || strings.Contains(item.name, "credential") {
		t.Fatal("secret in fixed event")
	}
	telemetry.log("rpc", "")
	telemetry.log("rpc", "")
	if telemetry.dropped.Load() != 1 {
		t.Fatal("unbounded log queue")
	}
}

func TestConfigDefaultsAndExplicitOverrides(t *testing.T) {
	typ := reflect.TypeFor[Config]()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if key := field.Tag.Get("env"); key != "" {
			if _, ok := field.Tag.Lookup("envDefault"); !ok {
				t.Fatal("missing default", field.Name)
			}
			t.Setenv(key, "")
		}
	}
	c, err := Parse("relay", []string{"--version"})
	if err != nil || c.HTTP != "127.0.0.1:9190" || c.Listen != ":9443" || c.ID != "" || c.Key != "" {
		t.Fatal(c, err)
	}
	t.Setenv("ENDLESSNET_RELAY_HTTP_LISTEN", "127.0.0.1:9290")
	c, err = Parse("relay", []string{"--version"})
	if err != nil || c.HTTP != "127.0.0.1:9290" {
		t.Fatal(c.HTTP, err)
	}
	if _, err := Parse("relay", nil); err == nil {
		t.Fatal("defaults invented relay identity or TLS credentials")
	}
}
