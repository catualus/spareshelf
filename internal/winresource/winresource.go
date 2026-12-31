// Package winresource exists only to hold a test.
//
// The thing under test is the built executable's Windows resource table, which
// is produced by the build script rather than by any Go code — so there is no
// package it naturally belongs to, and putting it in one of the real packages
// would tie an unrelated concern to it.
package winresource
