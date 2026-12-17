package machinefile

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// BoundaryError reports a path that violates the machine-file boundary or safety rules. It keeps the
// same RPC code and message the node root package returned before the core moved here.
func BoundaryError(msg string) error {
	return &rpc.Error{Code: proto.CodeMachineFileBoundary, Message: msg}
}

// BinaryError reports content that is binary or otherwise not valid editable text.
func BinaryError(msg string) error {
	return &rpc.Error{Code: proto.CodeMachineFileBinary, Message: msg}
}

// TooLargeError reports a payload over the editable-size limit.
func TooLargeError(msg string) error {
	return &rpc.Error{Code: proto.CodeTooLarge, Message: msg}
}

// NotEmptyError reports a directory that is not empty and therefore cannot be deleted.
func NotEmptyError() error {
	return &rpc.Error{
		Code:    proto.CodeMachineFileNotEmpty,
		Message: "directory is not empty; only empty directories can be deleted",
	}
}
