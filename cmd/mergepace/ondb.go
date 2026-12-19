package main

import "github.com/mergepace/mergepace/internal/store"

// openConn is an open for a connection getter: errNoDB until it connects.
func openConn(conn func() *store.DB) func() (*store.DB, error) {
	return func() (*store.DB, error) {
		if db := conn(); db != nil {
			return db, nil
		}
		return nil, errNoDB
	}
}
