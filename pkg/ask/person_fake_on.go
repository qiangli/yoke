//go:build bashy_ask_fake

package ask

// fakePerson is true only in a binary built with -tags bashy_ask_fake, for
// tests that drive the real command. Never a release build.
const fakePerson = true
