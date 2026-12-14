package agent

import (
	"fmt"
)

// The application's public address in its environment. Frameworks ask for
// it in their production configuration (Rails' allowed hosts and mailer
// links, absolute URLs elsewhere), and an application that requires it
// fails its very first build without it. The agent knows the hostname, so
// an application it created gets
//
//	APP_HOST=<hostname>
//	APP_URL=https://<hostname>
//
// in its environment file: when it is created, and before every release
// for a variable that is still missing (applications created before this,
// or one the operator removed and a release needs again). A value that is
// set, by the operator or by an earlier run, is never changed: after a
// change of hostname the operator edits it under Environment. Applications
// the agent did not create keep their environment files as they are.

// nativeHostVariables are the address variables for a hostname.
func nativeHostVariables(domain string) map[string]string {
	if domain == "" {
		return map[string]string{}
	}
	return map[string]string{"APP_HOST": domain, "APP_URL": "https://" + domain}
}

// ensureNativeHostVariables adds the address variables a created
// application's environment file does not define yet.
func (m *Manager) ensureNativeHostVariables(id string, policy NativeReleasePolicy) error {
	a, created := m.nativeCreatedApp(id)
	if !created || a.Domain == "" || len(policy.EnvFiles) == 0 {
		return nil
	}
	values, err := nativeReleaseEnvValues(policy)
	if err != nil {
		return err
	}
	changes := map[string]*string{}
	for key, value := range nativeHostVariables(a.Domain) {
		if _, set := values[key]; !set {
			changes[key] = &value
		}
	}
	if len(changes) == 0 {
		return nil
	}
	if err := rewriteNativeReleaseEnvFiles(policy.EnvFiles, changes); err != nil {
		return fmt.Errorf("the application's address could not be added to its environment: %w", err)
	}
	return nil
}
