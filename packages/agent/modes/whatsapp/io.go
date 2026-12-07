package whatsapp

import (
	"io"
	"os"
)

// stderr is a tiny hook so tests can redirect bot logging.
var stderr = func() io.Writer { return os.Stderr }

// stdout is the same hook for the pairing flow's QR output.
var stdout = func() io.Writer { return os.Stdout }
