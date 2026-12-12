//go:build !unix

package main

func suspendProcess() error {
	return nil
}
