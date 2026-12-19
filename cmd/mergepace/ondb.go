package main

import "github.com/mergepace/mergepace/internal/store"

// onDB runs read on the database open gives, or returns open's error when
// it isn't connected: one place for the small store adapters' pattern.
func onDB[T any](open func() (*store.DB, error), read func(*store.DB) (T, error)) (T, error) {
	db, err := open()
	if err != nil {
		var zero T
		return zero, err
	}
	return read(db)
}

// openConn is an open for a connection getter: errNoDB until it connects.
func openConn(conn func() *store.DB) func() (*store.DB, error) {
	return func() (*store.DB, error) {
		if db := conn(); db != nil {
			return db, nil
		}
		return nil, errNoDB
	}
}
