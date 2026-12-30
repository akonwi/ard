package native

import "github.com/akonwi/ard/compiler/ownership"

// Every plan the tests make is checked against itself.
func init() { ownership.VerifyPlans = true }
