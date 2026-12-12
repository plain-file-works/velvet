// Package acf reads and writes portable conversation archives. Each file owns
// its journal and attachments. Copies can be continued independently. Writers
// hold an exclusive lock and publish complete snapshots by atomic replacement.
//
// Changes to persisted fields, archive layout, or these guarantees require
// agreement on the file format described in docs/acf.md.
package acf
