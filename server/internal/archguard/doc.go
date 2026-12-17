// Package archguard holds only tests that read the server's source: they pin the import boundaries between the
// contract packages and the parts (the hub, the manager, the node), docs/server/architecture.md "Contract packages",
// where the entry points reap inherited children (osproc.ReapInherited), ahead of any child they start, and that every
// listener comes from osproc.Listen or osproc.FileListener, so no child inherits a connection on macOS. They also
// freeze the names of the central lists a domain registers around (docs/server/architecture.md "Registering a
// domain's entries"), and keep the bus methods the assistant kernel's modules answer off the central dispatch
// (kernel_bus_test.go; "Validated and sealed"), and hold the assistant's root package to counts that only fall
// (assistant_root_test.go; "The assistant root package"). The legacy internal_temp modules keep frozen production
// file and line counts that only fall (internal_temp_size_test.go), and every direct child package under internal/,
// internal/assistant/ and internal/node/ is admitted in internal_packages.txt with a refactor-split or
// core-capability class for anything added after the inventory landed (internal_packages_test.go).
package archguard
