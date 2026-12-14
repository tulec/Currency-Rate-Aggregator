package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"currency-rate-aggregator/internal/service"
	"github.com/stretchr/testify/require"
)

func TestRateHandlersMapOverloadToRetryableServiceUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "rates", path: "/rates?currency=USD"},
		{name: "convert", path: "/convert?from=USD&to=EUR&amount=10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			fetcher := &fakeRateFetcher{err: fmt.Errorf("fresh request admission: %w", service.ErrOverloaded)}

			NewRouter(fetcher, nil).ServeHTTP(rec, req)

			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Equal(t, "1", rec.Header().Get("Retry-After"))
			assertErrorResponse(t, rec, service.ErrOverloaded.Error())
		})
	}
}
