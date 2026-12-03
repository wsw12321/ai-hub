package gatewayplugin

import (
	"slices"
	"sync"
)

type accountListRead struct {
	done     chan struct{}
	accounts []Account
	code     string
}

type accountListReads struct {
	mu      sync.Mutex
	pending map[string]*accountListRead
}

// Collapse overlapping management listings across the entire inventory and
// native CPA status refresh. There is no completed-result cache. Mutations
// deliberately use Inventory.Find and refreshAccountStatuses directly so
// their confirmation cannot join a read started before the mutation.
func (p *Plugin) readAccountList(provider string) ([]Account, string) {
	reads := &p.accountLists
	reads.mu.Lock()
	if read := reads.pending[provider]; read != nil {
		reads.mu.Unlock()
		<-read.done
		return slices.Clone(read.accounts), read.code
	}
	read := &accountListRead{done: make(chan struct{})}
	if reads.pending == nil {
		reads.pending = make(map[string]*accountListRead)
	}
	reads.pending[provider] = read
	reads.mu.Unlock()

	accounts, err := p.inventory.Accounts(provider)
	if err != nil {
		read.code = "account_registry_unavailable"
	} else if err = p.refreshAccountStatuses(accounts); err != nil {
		read.code = "account_status_unavailable"
	} else {
		read.accounts = accounts
	}
	reads.mu.Lock()
	delete(reads.pending, provider)
	close(read.done)
	reads.mu.Unlock()
	return slices.Clone(read.accounts), read.code
}
