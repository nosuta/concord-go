package store_test

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/store/storetest"
)

func TestMemStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) (store.Store, func()) {
		return store.NewMemStore(), nil
	})
}
