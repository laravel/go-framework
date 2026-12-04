//go:build !windows

package maintenance

func retry(op func() error) error {
	return op()
}
