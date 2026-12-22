package httpapi

import (
	"crypto/sha256"
	"errors"
	"sync"

	"github.com/example/camunda-order-automation/internal/domain"
)

var errOrderConflict = errors.New("orderId already exists with a different payload")

type startOutcome struct {
	res domain.StartProcessResult
	err error
}

type orderEntry struct {
	done        chan struct{}
	fingerprint [sha256.Size]byte
	outcome     startOutcome
}

// orderStore serializes process creation per orderId so retries are idempotent.
type orderStore struct {
	mu     sync.Mutex
	orders map[string]*orderEntry
}

func newOrderStore() *orderStore {
	return &orderStore{orders: make(map[string]*orderEntry)}
}

func (s *orderStore) Start(
	orderID string,
	fingerprint [sha256.Size]byte,
	start func() (domain.StartProcessResult, error),
) (domain.StartProcessResult, bool, error) {
	for {
		s.mu.Lock()
		entry, exists := s.orders[orderID]
		if !exists {
			entry = &orderEntry{done: make(chan struct{}), fingerprint: fingerprint}
			s.orders[orderID] = entry
			s.mu.Unlock()

			res, err := start()
			entry.outcome = startOutcome{res: res, err: err}
			if err != nil {
				s.mu.Lock()
				if s.orders[orderID] == entry {
					delete(s.orders, orderID)
				}
				s.mu.Unlock()
			}
			close(entry.done)
			return res, false, err
		}
		s.mu.Unlock()

		<-entry.done
		if entry.outcome.err != nil {
			continue
		}
		if entry.fingerprint != fingerprint {
			return domain.StartProcessResult{}, false, errOrderConflict
		}
		return entry.outcome.res, true, nil
	}
}
