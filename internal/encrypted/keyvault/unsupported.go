//go:build !(darwin && arm64 && !ios) && !(linux && (amd64 || arm64) && !android)

package keyvault

import "context"

func readImage(context.Context, string) ([]byte, error) { return nil, unavailable }
func publish(context.Context, string, []byte) error     { return unavailable }
