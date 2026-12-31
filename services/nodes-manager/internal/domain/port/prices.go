package port

import (
	"context"
	"errors"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// ErrNoPrice: the price list has no price for the machine, such as an
// unknown or shared-core type.
var ErrNoPrice = errors.New("no list price")

// Price is one machine's list price.
type Price struct {
	USDPerHour float64
	// Source names the list, such as "aws spot prices".
	Source string
}

// PriceList is one cloud's public price list.
type PriceList interface {
	// Cloud is the cloud it prices: aws, azure or gcp.
	Cloud() string
	// HourlyPrice is the machine's price an hour, at its capacity type.
	HourlyPrice(ctx context.Context, m entity.Machine) (Price, error)
}
