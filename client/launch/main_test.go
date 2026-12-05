package launch

import (
	"testing"

	"github.com/djylb/lifecycle/lifecycletest"
	"github.com/djylb/nps/lib/installid"
)

func TestMain(m *testing.M) {
	// A fixed secret keeps the install ID off the host's sources.
	installid.Configure("launch-test")
	lifecycletest.VerifyMain(m)
}
