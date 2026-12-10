package cliartifact

import "fmt"

// Fixture-only main-package init. Resolver mutations never alter this source.
// The compiled root survives renames, byte copies and a scrubbed environment.
func entryTicketSource(directory, nonce string) []byte {
	return []byte(fmt.Sprintf(`package main
import (
 "errors"
 "fmt"
 "io/fs"
 "os"
)
func init() {
 refuse := func(reason string) { fmt.Fprintln(os.Stderr, "fixture_entry_ticket_refused: " + reason); os.Exit(97) }
 root, err := os.OpenRoot(%q)
 if err != nil { refuse("missing root"); return }
 defer root.Close()
 info, err := root.Stat(".")
 if err != nil || !info.IsDir() || info.Mode().Perm()!=0700 { refuse("non-private root"); return }
 nonce, err := root.ReadFile("nonce")
 if err != nil || string(nonce)!=%q { refuse("nonce mismatch"); return }
 for n:=0;n<4;n++ {
  f,err:=root.OpenFile(fmt.Sprintf("entry-%%d",n),os.O_CREATE|os.O_EXCL|os.O_WRONLY,0600)
  if err==nil { if err=f.Close();err!=nil { refuse("close") }; return }
  if !errors.Is(err,fs.ErrExist) { refuse("claim"); return }
 }
 refuse("exhausted")
}
`, directory, nonce))
}
