package cache

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestAgainstARealServer runs the client against a real Valkey or Redis when VALKEY_TEST_URL is set,
// for example: docker run --rm -p 6379:6379 valkey/valkey:8 and VALKEY_TEST_URL=redis://localhost:6379.
func TestAgainstARealServer(t *testing.T) {
	url := os.Getenv("VALKEY_TEST_URL")
	if url == "" {
		t.Skip("VALKEY_TEST_URL not set")
	}
	c := mustNew(t, Config{Enabled: true, URL: url, Prefix: "gbtest:" + time.Now().Format("150405.000") + ":"})
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.SetEx(ctx, c.Key("k"), "1", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Exists(ctx, c.Key("k")); err != nil || !ok {
		t.Fatalf("exists: %v %v", ok, err)
	}
	for want := int64(1); want <= 4; want++ {
		if n, err := c.Hit(ctx, "live", "203.0.113.9", 700*time.Millisecond); err != nil || n != want {
			t.Fatalf("hit %d: %d %v", want, n, err)
		}
	}
	time.Sleep(900 * time.Millisecond)
	if n, _ := c.Hit(ctx, "live", "203.0.113.9", 700*time.Millisecond); n != 1 {
		t.Fatalf("a new window should restart the count, got %d", n)
	}
	time.Sleep(1200 * time.Millisecond)
	if ok, _ := c.Exists(ctx, c.Key("k")); ok {
		t.Fatal("the key should have expired")
	}
}
