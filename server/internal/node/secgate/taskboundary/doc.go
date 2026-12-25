// Package taskboundary evaluates structured, deterministically enforced task boundary
// constraints for node hooks and runtime permission gates. All checks fail closed on
// malformed inputs, unparseable shell commands, symlink escapes, or unverified targets.
//
//persona:layer library
package taskboundary
