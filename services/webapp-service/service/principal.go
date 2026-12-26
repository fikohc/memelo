package service

import (
	"fmt"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/google/uuid"
)

// Principal is the logged-in user a request acts for; nil is an anonymous
// visitor.
type Principal struct {
	UserId    uuid.UUID
	AccountId uuid.UUID
	Username  string
}

// Accounts decides which accounts a request reads and writes. Everybody reads
// the public account; a user also reads their own and writes only that one.
type Accounts struct {
	public string
}

func NewAccounts(cfg *conf.Config) (Accounts, error) {
	public, err := uuid.Parse(cfg.PublicAccountId())
	if err != nil {
		return Accounts{}, fmt.Errorf("account.Id must be a UUID: %w", err)
	}
	return Accounts{public: public.String()}, nil
}

// Read is the accounts p searches and reads memes in: the public one, and
// the user's own first.
func (a Accounts) Read(p *Principal) []string {
	if p == nil {
		return []string{a.public}
	}
	return []string{p.AccountId.String(), a.public}
}

// Write is the one account p changes memes in: the user's own.
func (a Accounts) Write(p Principal) []string {
	return []string{p.AccountId.String()}
}

// Owns reports whether p may change a meme of the account accountId.
func (a Accounts) Owns(p *Principal, accountId string) bool {
	return p != nil && accountId != "" && accountId == p.AccountId.String()
}
