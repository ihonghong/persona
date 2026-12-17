// Package agy contains the Antigravity (agy) CLI adapter logic shared by the
// node runtime and the model runner: sign-in identity resolution, account
// source fallback, profile and launcher support.
//
// The package is intentionally free of any dependency on the node connection
// kernel; the node package injects the few environment and state callbacks the
// longer-lived runtime paths need.
//
//persona:layer library
package agy
