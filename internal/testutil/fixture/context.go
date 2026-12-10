package fixture

import (
	"context"
	"sync"
)

type ContextPacket struct {
	Kind     string            `json:"kind"`
	Subject  string            `json:"subject"`
	Evidence []string          `json:"evidence"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

type ContextProvider struct {
	mu      sync.Mutex
	packets map[string][]ContextPacket
}

func NewContextProvider(packets ...ContextPacket) *ContextProvider {
	p := &ContextProvider{packets: make(map[string][]ContextPacket)}
	for _, packet := range packets {
		p.packets[packet.Subject] = append(p.packets[packet.Subject], clonePacket(packet))
	}
	return p
}

func (p *ContextProvider) Add(ctx context.Context, packet ContextPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.packets[packet.Subject] = append(p.packets[packet.Subject], clonePacket(packet))
	return nil
}

func (p *ContextProvider) Hydrate(ctx context.Context, subject string) ([]ContextPacket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	packets := p.packets[subject]
	out := make([]ContextPacket, 0, len(packets))
	for _, packet := range packets {
		out = append(out, clonePacket(packet))
	}
	return out, nil
}

func clonePacket(packet ContextPacket) ContextPacket {
	out := packet
	if packet.Evidence != nil {
		out.Evidence = append([]string(nil), packet.Evidence...)
	}
	if packet.Metadata != nil {
		out.Metadata = make(map[string]string, len(packet.Metadata))
		for k, v := range packet.Metadata {
			out.Metadata[k] = v
		}
	}
	return out
}
