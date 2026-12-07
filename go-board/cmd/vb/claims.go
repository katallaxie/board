package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"time"

	board "github.com/vercel/board/go-board"
)

type storedClaim struct {
	Epoch int64     `json:"epoch"`
	Token string    `json:"token"`
	Until time.Time `json:"until"`
}

func claimsPath(o options) (string, error) {
	if path := os.Getenv("VB_CLAIMS_FILE"); path != "" { return path, nil }
	config, err := os.UserConfigDir()
	if err != nil { return "", err }
	return filepath.Join(config, "board", "claims.json"), nil
}

func readClaims(o options) (map[string]storedClaim, string, error) {
	path, err := claimsPath(o)
	if err != nil { return nil, "", err }
	claims := map[string]storedClaim{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) { return nil, path, err }
	if err == nil && len(data) != 0 {
		if err := json.Unmarshal(data, &claims); err != nil { return nil, path, fmt.Errorf("read claim store: %w", err) }
	}
	return claims, path, nil
}

func writeClaims(path string, claims map[string]storedClaim) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { return err }
	data, err := json.Marshal(claims)
	if err != nil { return err }
	temp, err := os.CreateTemp(filepath.Dir(path), ".claims-*.tmp")
	if err != nil { return err }
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0600); err != nil { temp.Close(); return err }
	if _, err := temp.Write(data); err != nil { temp.Close(); return err }
	if err := temp.Sync(); err != nil { temp.Close(); return err }
	if err := temp.Close(); err != nil { return err }
	return os.Rename(name, path)
}

func saveClaim(o options, id string, claim board.TaskClaim) error {
	claims, path, err := readClaims(o)
	if err != nil { return err }
	claims[id] = storedClaim{Epoch:claim.Epoch,Token:claim.Token,Until:claim.Until}
	return writeClaims(path,claims)
}

func loadClaim(o options, id string) (storedClaim, error) {
	claims, _, err := readClaims(o)
	if err != nil { return storedClaim{}, err }
	claim, ok := claims[id]
	if !ok { return storedClaim{}, fmt.Errorf("no saved claim for %s; claim the task first", ref(id)) }
	if claim.Epoch <= 0 || claim.Token == "" { return storedClaim{}, fmt.Errorf("saved claim for %s is invalid", ref(id)) }
	return claim,nil
}

func dropClaim(o options, id string) error {
	claims,path,err:=readClaims(o)
	if err!=nil{return err}
	delete(claims,id)
	return writeClaims(path,claims)
}
