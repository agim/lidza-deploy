package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/agim/lidza-deploy/internal/envscan"
)

// checkNativeRailsMasterKey says whether the application's saved
// RAILS_MASTER_KEY opens the encrypted credentials file it is given (the one
// committed in the application's repository). It answers with a state only;
// neither the key nor the decrypted contents leave the host.
func (m *Manager) checkNativeRailsMasterKey(w http.ResponseWriter, r *http.Request) {
	a, err := m.nativeApp(r.PathValue("id"))
	if err != nil {
		Fail(w, 409, err)
		return
	}
	var in struct {
		Encrypted string `json:"encrypted"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil || in.Encrypted == "" {
		Fail(w, 400, errors.New("send the encrypted credentials file"))
		return
	}
	state, err := m.nativeRailsMasterKeyState(a, in.Encrypted)
	if err != nil {
		Fail(w, 409, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, 200, map[string]string{"state": state})
}

// nativeRailsMasterKeyState reads the application's saved environment the way
// its settings do and tests its key against the file.
func (m *Manager) nativeRailsMasterKeyState(a NativeApplication, encrypted string) (string, error) {
	values := map[string]string{}
	if m.nativeReleaseManaged(a.ID) {
		_, policy, err := m.nativeReleasePolicy(a.ID)
		if err != nil {
			return "", err
		}
		if values, err = nativeReleaseEnvValues(policy); err != nil {
			return "", err
		}
	} else {
		values = m.nativeEnvironment(a.Name)
	}
	return envscan.RailsMasterKeyState([]byte(encrypted), values["RAILS_MASTER_KEY"]), nil
}
