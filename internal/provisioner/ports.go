package provisioner

import (
	"fmt"
	"sync"
)

// PortPool hands out host ports from a configured range and reclaims them
// when a replica is torn down. Allocations survive process restart by
// reserving any ports already recorded on stored tenants.
type PortPool struct {
	mu    sync.Mutex
	start int
	end   int
	used  map[int]string // port -> tenantID
}

func NewPortPool(start, end int) *PortPool {
	return &PortPool{
		start: start,
		end:   end,
		used:  map[int]string{},
	}
}

func (p *PortPool) Reserve(port int, tenantID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if port > 0 {
		p.used[port] = tenantID
	}
}

func (p *PortPool) Allocate(tenantID string) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port := p.start; port <= p.end; port++ {
		if _, taken := p.used[port]; !taken {
			p.used[port] = tenantID
			return port, nil
		}
	}
	return 0, fmt.Errorf("host port pool exhausted (%d-%d)", p.start, p.end)
}

func (p *PortPool) Release(port int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.used, port)
}

func (p *PortPool) ReleaseTenant(tenantID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port, id := range p.used {
		if id == tenantID {
			delete(p.used, port)
		}
	}
}
