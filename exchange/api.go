// Copyright (c) 2023 BVK Chaitanya

package exchange

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/bvk/tradebot/gobs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/visvasity/topic"
)

var (
	ErrNoFund   = errors.New("insufficient fund")
	ErrNeedsAck = errors.New("needs user acknowledgment")

	// ErrTaxLotsMismatch is returned by LimitSellTaxLots when the named lots
	// no longer hold the shares the sell is for, say because another sale
	// took some of them.
	ErrTaxLotsMismatch = errors.New("tax lots don't match the sell size")
)

// RetryAfter wraps an error that should not be retried before At — e.g. an
// exchange whose trading session is temporarily closed. Callers should wait
// until At (interruptibly) and retry with fresh market data rather than
// immediately re-attempting and hammering the exchange.
type RetryAfter struct {
	At  time.Time
	Err error
}

func (e *RetryAfter) Error() string {
	return fmt.Sprintf("retry after %s: %v", e.At.Format(time.RFC3339), e.Err)
}

func (e *RetryAfter) Unwrap() error { return e.Err }

// RetryAfterTime returns the retry-after time when err (or an error it wraps)
// is a *RetryAfter.
func RetryAfterTime(err error) (time.Time, bool) {
	var ra *RetryAfter
	if errors.As(err, &ra) {
		return ra.At, true
	}
	return time.Time{}, false
}

type Messenger interface {
	SendMessage(ctx context.Context, at time.Time, fmtstr string, args ...any)
}

type DisplayRunner interface {
	RunWithDisplay(cmd *exec.Cmd) error
}

type Order interface {
	ServerID() string
	ClientID() uuid.UUID
	OrderSide() string
}

type OrderUpdate interface {
	ServerID() string
	ClientID() uuid.UUID

	CreatedAt() gobs.RemoteTime

	ExecutedFee() decimal.Decimal
	ExecutedSize() decimal.Decimal
	ExecutedValue() decimal.Decimal

	IsDone() bool
	OrderStatus() string
}

type OrderDetail interface {
	Order
	OrderUpdate

	FinishedAt() gobs.RemoteTime
}

type PriceUpdate interface {
	PricePoint() (decimal.Decimal, gobs.RemoteTime)
}

type BalanceUpdate interface {
	Balance() (string, decimal.Decimal)
}

type Product interface {
	io.Closer

	AccountName() string
	ExchangeName() string

	ProductID() string
	BaseMinSize() decimal.Decimal

	GetPriceUpdates() (*topic.Receiver[PriceUpdate], error)
	GetOrderUpdates() (*topic.Receiver[OrderUpdate], error)

	LimitBuy(ctx context.Context, clientID uuid.UUID, size, price decimal.Decimal) (Order, error)
	LimitSell(ctx context.Context, clientID uuid.UUID, size, price decimal.Decimal) (Order, error)

	Get(ctx context.Context, serverID string) (OrderDetail, error)
	Cancel(ctx context.Context, serverID string) error
}

// Greeks holds the option sensitivities for an options contract.
type Greeks struct {
	Delta decimal.Decimal
	Gamma decimal.Decimal
	Theta decimal.Decimal
	Vega  decimal.Decimal
	Rho   decimal.Decimal
	IV    decimal.Decimal // implied volatility
}

// OptionsProduct represents an open options contract ready for trading.
// Analogous to Product but for options.
type OptionsProduct interface {
	io.Closer

	// Contract identity.
	ContractID() string
	Underlying() string
	OptionType() string // "CALL" or "PUT"
	Strike() decimal.Decimal
	Expiry() time.Time
	ContractSize() decimal.Decimal // shares per contract, typically 100

	AccountName() string
	ExchangeName() string

	GetPriceUpdates() (*topic.Receiver[PriceUpdate], error)
	GetOrderUpdates() (*topic.Receiver[OrderUpdate], error)

	// GetGreeks fetches a current snapshot of the option sensitivities.
	GetGreeks(ctx context.Context) (*Greeks, error)

	// LimitBuyToOpen / LimitSellToOpen are used to enter a new options position.
	// LimitBuyToClose / LimitSellToClose are used to exit an existing position.
	// numContracts is the number of contracts (not shares).
	LimitBuyToOpen(ctx context.Context, clientID uuid.UUID, numContracts, limitPrice decimal.Decimal) (Order, error)
	LimitSellToOpen(ctx context.Context, clientID uuid.UUID, numContracts, limitPrice decimal.Decimal) (Order, error)
	LimitBuyToClose(ctx context.Context, clientID uuid.UUID, numContracts, limitPrice decimal.Decimal) (Order, error)
	LimitSellToClose(ctx context.Context, clientID uuid.UUID, numContracts, limitPrice decimal.Decimal) (Order, error)

	Get(ctx context.Context, serverID string) (OrderDetail, error)
	Cancel(ctx context.Context, serverID string) error
}

type Exchange interface {
	ExchangeName() string

	Accounts(context.Context) ([]Account, error)
}

type Account interface {
	io.Closer

	AccountName() string
	ExchangeName() string

	// GetBalanceUpdates is a channel that sends update notifications
	// asynchronously when any asset balance (available for orders) changes on
	// the exchange.
	GetBalanceUpdates() (*topic.Receiver[BalanceUpdate], error)

	// CanDedupOnClientUUID returns true if exchange back is able to maintain
	// unique client-id constraint (eg: Coinbase). Must return false, if exchange
	// does not or cannot maintain client id uniqueness.
	//
	// For exchanges that return true, we expect that BUY/SELL orders with same
	// client-uuid will receive the existing or expired or completed, older
	// server order.
	CanDedupOnClientUUID() bool

	OpenSpotProduct(ctx context.Context, productID string) (Product, error)

	GetSpotProduct(ctx context.Context, base, quote string) (*gobs.Product, error)

	GetOrder(ctx context.Context, productID string, serverID string) (OrderDetail, error)
}

type TaxLotResolver interface {
	ResolveTaxLots(ctx context.Context, serverIDs []string) ([]gobs.TaxLotID, decimal.Decimal, error)
}

type TaxLotSeller interface {
	LimitSellTaxLots(ctx context.Context, clientID uuid.UUID, size, price decimal.Decimal, lots []gobs.TaxLotID) (Order, error)
}

// AssignedLotFinder finds the lot a put assignment put into the account:
// shares of the product acquired around at whose cost is basis per share
// (the strike less the premium kept, net of fees). It returns an error when
// no single lot matches.
type AssignedLotFinder interface {
	FindAssignedLot(ctx context.Context, shares decimal.Decimal, at time.Time, basis decimal.Decimal) (gobs.TaxLotID, error)
}

// TaxLotChecker reports how many shares the given lots still hold, so a
// caller can tell before a sell whether the lots still cover it.
type TaxLotChecker interface {
	TaxLotsSize(ctx context.Context, lots []gobs.TaxLotID) (decimal.Decimal, error)
}

// OptionsAccount is implemented by accounts that support options trading.
// Algorithms requiring options use this interface directly; accounts that
// don't support options simply don't implement it.
type OptionsAccount interface {
	Account

	// GetOptionsChain returns all available option contracts for the given
	// underlying across all expirations and types.
	GetOptionsChain(ctx context.Context, underlying string) ([]*gobs.OptionContract, error)

	// GetOptionsProduct returns a read-only metadata snapshot for a specific contract.
	GetOptionsProduct(ctx context.Context, contractID string) (*gobs.OptionContract, error)

	// OpenOptionsProduct opens a specific options contract for active trading.
	OpenOptionsProduct(ctx context.Context, contractID string) (OptionsProduct, error)

	// GetOptionsSettlement reports how a contract this account wrote
	// stands. "assigned" and "expired" must come from explicit broker
	// records, never inferred from the calendar or from the contract
	// disappearing from the account.
	GetOptionsSettlement(ctx context.Context, contractID string) (*OptionsSettlement, error)

	// GetOptionHolding returns how many contracts of contractID this
	// account holds short, from a recent portfolio snapshot; zero if none.
	// It only says when to ask GetOptionsSettlement: a contract missing
	// from the portfolio isn't an outcome.
	GetOptionHolding(ctx context.Context, contractID string) (decimal.Decimal, error)

	// GetOptionsOrderByClientID finds an options order this account placed
	// with the given client ID, including filled and canceled ones. Returns
	// os.ErrNotExist if no such order was ever placed. Crash recovery
	// depends on it: the broker can't dedupe client IDs, so an order placed
	// just before a crash is found here or not at all.
	GetOptionsOrderByClientID(ctx context.Context, clientID uuid.UUID) (OrderDetail, error)
}

// OptionsSettlement is broker truth about a contract this account wrote.
type OptionsSettlement struct {
	Status    string          // "open" | "assigned" | "expired" | "closed"
	Key       string          // broker transaction ID, for assigned/expired/closed
	Contracts decimal.Decimal // contracts assigned, expired or bought back
	Fee       decimal.Decimal // assignment fee, if the broker charges one; buy-back fees
	At        time.Time

	// Cost is what the buy-back paid, in dollars, fees excluded; "closed"
	// only.
	Cost decimal.Decimal
}
