// Command concord-broker is the blind CORD-07 token broker (protocol §2).
// It mints short-lived SFU tokens to holders of a Channel's voice_key; see
// server.go for the contract. Deploy it behind TLS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("concord-broker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		addr       = fs.String("addr", ":8787", "listen address")
		livekitURL = fs.String("livekit-url", os.Getenv("CONCORD_BROKER_LIVEKIT_URL"), "SFU websocket URL returned to clients")
		apiKey     = fs.String("api-key", os.Getenv("CONCORD_BROKER_API_KEY"), "SFU API key that signs tokens")
		apiSecret  = fs.String("api-secret", os.Getenv("CONCORD_BROKER_API_SECRET"), "SFU API secret")
		tokenTTL   = fs.Duration("token-ttl", 10*time.Minute, "minted token lifetime")
		publicURL  = fs.String("public-url", os.Getenv("CONCORD_BROKER_PUBLIC_URL"), "canonical base URL (scheme and host, no path)")
		trustProxy = fs.Bool("trust-proxy", false, "honor X-Forwarded-Proto/Host/For (set only behind a trusted reverse proxy)")
		perIP      = fs.Int("rate-per-ip", 60, "max grant requests per IP per window (0 disables)")
		perRoom    = fs.Int("rate-per-room", 120, "max grant requests per room per window (0 disables)")
		rateWindow = fs.Duration("rate-window", time.Minute, "rate limit window")
		tlsCert    = fs.String("tls-cert", "", "TLS certificate file (optional)")
		tlsKey     = fs.String("tls-key", "", "TLS private key file (optional)")
	)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "concord-broker — blind CORD-07 SFU token broker")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	srv, err := New(Config{
		LiveKitURL: *livekitURL,
		APIKey:     *apiKey,
		APISecret:  *apiSecret,
		TokenTTL:   *tokenTTL,
		PublicURL:  *publicURL,
		TrustProxy: *trustProxy,
		PerIP:      *perIP,
		PerRoom:    *perRoom,
		Window:     *rateWindow,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(stderr, "listening on %s (probe %s)\n", *addr, pathPrefix)
	if *tlsCert != "" || *tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		fmt.Fprintln(stderr, "note: serving plain HTTP; terminate TLS at a reverse proxy — the grant is a bearer credential for its freshness window")
		err = httpSrv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
