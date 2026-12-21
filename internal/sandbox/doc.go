// Package sandbox holds nothing itself; its subpackages are code and scripts
// that run inside containers, plus the host-side parsers for what they
// report. Anything produced inside a container is untrusted: parsers here
// reject malformed input and never treat missing data as "clean".
package sandbox
