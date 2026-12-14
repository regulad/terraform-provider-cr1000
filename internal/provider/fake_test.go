// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"os"
	"os/exec"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// fakeConfig is the provider block every resource test's configuration
// starts with; the fake router's client replaces what it names.
const fakeConfig = `
provider "cr1000" {
  url      = "https://fake.invalid"
  password = "fake-password"
}
`

// withFakeRouter points the provider at r for the rest of the test, and
// returns the provider factories for resource.UnitTest. The tests run
// OpenTofu, from TF_ACC_TERRAFORM_PATH or else the tofu on PATH, and skip
// without one rather than letting terraform-plugin-testing download
// Terraform. Each test fails if it leaves a session signed in, or if the
// fake router refused a request.
func withFakeRouter(t *testing.T, r *fakerouter.Router) map[string]func() (tfprotov6.ProviderServer, error) {
	t.Helper()
	if os.Getenv("TF_ACC_TERRAFORM_PATH") == "" {
		tofu, err := exec.LookPath("tofu")
		if err != nil {
			t.Skip("the resource tests need OpenTofu: set TF_ACC_TERRAFORM_PATH or put tofu on PATH")
		}
		t.Setenv("TF_ACC_TERRAFORM_PATH", tofu)
	}
	t.Setenv("TF_ACC_PROVIDER_HOST", "registry.opentofu.org")
	t.Setenv("TF_ACC_PROVIDER_NAMESPACE", "regulad")
	c := r.Start(t)
	old := newClient
	newClient = func(string, string) *client.Client { return c }
	t.Cleanup(func() {
		newClient = old
		if n := r.OpenSessions(); n != 0 {
			t.Errorf("%d sessions left signed in", n)
		}
		defer r.Lock()()
		for _, e := range r.Errors {
			t.Errorf("the fake router refused: %s", e)
		}
	})
	return map[string]func() (tfprotov6.ProviderServer, error){
		"cr1000": providerserver.NewProtocol6WithError(New("test")()),
	}
}

// lastForm returns the fake router's last form, failing the test without one.
func lastForm(t *testing.T, r *fakerouter.Router) fakerouter.Form {
	t.Helper()
	defer r.Lock()()
	if len(r.Forms) == 0 {
		t.Fatal("no form was sent")
	}
	return r.Forms[len(r.Forms)-1]
}

// formCount returns how many forms the fake router has taken.
func formCount(r *fakerouter.Router) int {
	defer r.Lock()()
	return len(r.Forms)
}
