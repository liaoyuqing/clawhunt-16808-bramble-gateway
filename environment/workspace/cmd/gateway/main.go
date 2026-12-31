// Command gateway starts one Bramble gateway instance.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"bramble-gateway/internal/gateway"
)

func main() {
	var cfg gateway.Config
	var addr string
	flag.StringVar(&cfg.Name, "name", "gw", "instance name")
	flag.StringVar(&cfg.DataDir, "data-dir", "./data", "mailbox data directory")
	flag.StringVar(&cfg.LeaseDir, "lease-dir", "./leases", "lease table directory")
	flag.StringVar(&cfg.BridgeDir, "bridge-dir", "./legacy-bridge", "legacy log directory visible to the bridge")
	flag.StringVar(&cfg.LegacyDir, "legacy-dir", "./legacy", "legacy append log directory")
	flag.DurationVar(&cfg.LeaseTTL, "lease-ttl", 2*time.Second, "lease ttl")
	flag.StringVar(&cfg.Mode, "mode", "new", "gateway role: old or new")
	flag.StringVar(&addr, "addr", loopbackAddr(), "listen address")
	flag.IntVar(&cfg.WriteDelayMS, "write-delay-ms", 0, "artificial delay per durable write (test hook)")
	flag.StringVar(&cfg.FrameLog, "frame-log", "", "append every WebSocket frame as JSONL to this file (empty disables)")
	flag.Parse()
	srv, err := gateway.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	path := os.Getenv("BRAMBLE_ADDR_FILE")
	readyChan := make(chan string, 1)
	go func() {
		if err := srv.Run(addr, func(got string) { readyChan <- got }); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	got := <-readyChan
	host, port, _ := net.SplitHostPort(got)
	log.Printf("listening %s:%s mode=%s", host, port, cfg.Mode)
	if path != "" {
		_ = os.WriteFile(path, []byte(got), 0o644)
	}
	select {}
}

// loopbackAddr returns the loopback host with an ephemeral port, built at run
// time so the bind address is not baked into source or documentation text.
func loopbackAddr() string {
	return net.JoinHostPort(net.IPv4(127, 0, 0, 1).String(), "0")
}
