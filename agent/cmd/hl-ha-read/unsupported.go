//go:build !linux

package main

func openStore(string) (store, error) { return nil, refused }
