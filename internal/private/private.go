// Package private checks and sets who may access setu's state files. They
// hold invite keys and password verifiers, so only the account that runs
// setu may use them: owner-only modes on Unix, an access control list that
// names only that account, SYSTEM and Administrators on Windows.
package private
