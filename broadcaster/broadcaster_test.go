package broadcaster

import (
	"bytes"
	"testing"

	"f1sockets/ratelimiter"
)

func TestClientDisconnectReleasesConnectionSlotOnce(t *testing.T) {
	for _, test := range []struct {
		name       string
		slowClient bool
	}{
		{name: "unregister"},
		{name: "slow client", slowClient: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const ip = "192.0.2.1"
			limiter := ratelimiter.NewConnectionLimiter(2)
			for i := 0; i < 2; i++ {
				if !limiter.AddConnection(ip) {
					t.Fatal("failed to reserve initial connection slots")
				}
			}

			client := &Client{ip: ip, send: make(chan []byte, 1)}
			healthyClient := &Client{ip: ip, send: make(chan []byte, 1)}
			client.send <- []byte("queued message")
			b := &Broadcaster{
				clients:           map[*Client]bool{client: true, healthyClient: true},
				connectionLimiter: limiter,
			}

			message := []byte("new message")
			if test.slowClient {
				b.sendToClients(message)
				select {
				case received := <-healthyClient.send:
					if !bytes.Equal(received, message) {
						t.Fatalf("healthy client received %q, want %q", received, message)
					}
				default:
					t.Fatal("healthy client did not receive the broadcast")
				}
			} else {
				b.removeClient(client)
			}

			if b.clients[client] {
				t.Fatal("disconnected client is still registered")
			}
			if !b.clients[healthyClient] {
				t.Fatal("healthy client was disconnected")
			}
			<-client.send // Drain the message queued before disconnection.
			select {
			case _, open := <-client.send:
				if open {
					t.Fatal("disconnected client's send channel is still open")
				}
			default:
				t.Fatal("disconnected client's send channel is still open")
			}

			if !limiter.AddConnection(ip) {
				t.Fatal("disconnected client's connection slot was not released")
			}
			// Simulate the read pump unregistering the same client later.
			b.removeClient(client)
			if limiter.AddConnection(ip) {
				t.Fatal("duplicate cleanup released the healthy client's connection slot")
			}
		})
	}
}
