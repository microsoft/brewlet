package admission

import "fmt"

// InventoryUnavailable is an outage, not a determination that a requested ID
// is unknown or incompatible. Brewlet Pods cannot be pinned without inventory,
// so admission fails closed with a retryable error.
type InventoryUnavailable struct{ Cause error }

func (e *InventoryUnavailable) Error() string {
	return fmt.Sprintf("Brewlet inventory unavailable: %v", e.Cause)
}
func (e *InventoryUnavailable) Unwrap() error { return e.Cause }
