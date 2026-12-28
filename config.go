package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type Friend struct {
	Name       string `json:"name"`
	Key        string `json:"key"`
	Addr       string `json:"addr,omitempty"`
	PairSecret string `json:"pairSecret,omitempty"` // set until they've added us back
	Share      *Share `json:"share,omitempty"`      // shared folder synced with this friend
	Pinned     bool   `json:"pinned,omitempty"`     // kept at the top of the list
	Icon       string `json:"icon,omitempty"`       // "person", "pc", "phone" or "server"
}

type Config struct {
	Name       string     `json:"name"`
	Port       int        `json:"port"`
	Advertise  string     `json:"advertise,omitempty"` // address put in your invite; blank = auto-detect
	ReceiveDir string     `json:"receiveDir"`
	Relay      *RelayInfo `json:"relay,omitempty"`
	PairCode   string     `json:"pairCode"`   // your invite code: four words, good for one friend
	PairSecret string     `json:"pairSecret"` // one-time secret made from it
	Friends    []Friend   `json:"friends"`

	// Advanced, config file only: stay off the public services that help
	// friends find each other (see signal.go), or use different ones.
	LANOnly     bool     `json:"lanOnly,omitempty"`
	Boards      []string `json:"boards,omitempty"`
	StunServers []string `json:"stunServers,omitempty"`

	NoAutoUpdate bool `json:"noAutoUpdate,omitempty"`
}

// Store is the config file, safe for concurrent use.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// Set by the Android app before it starts; empty on a PC.
var phoneName, phoneReceiveDir string

func loadStore(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "config.json")}
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &s.cfg); err != nil {
			return nil, fmt.Errorf("reading %s: %w", s.path, err)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	if s.cfg.Name == "" {
		if s.cfg.Name = phoneName; s.cfg.Name == "" {
			s.cfg.Name, _ = os.Hostname()
		}
		if s.cfg.Name == "" {
			s.cfg.Name = "Me"
		}
	}
	if s.cfg.Port == 0 {
		s.cfg.Port = 47700
	}
	if phoneReceiveDir != "" {
		s.cfg.ReceiveDir = phoneReceiveDir
	}
	if s.cfg.ReceiveDir == "" {
		home, _ := os.UserHomeDir()
		s.cfg.ReceiveDir = filepath.Join(home, "Courier Received")
	}
	if s.cfg.PairSecret == "" || s.cfg.PairCode == "" {
		s.cfg.renewInvite()
	}
	return s, s.save()
}

// autoUpdate: LANOnly means staying off the internet, update checks included.
func (c Config) autoUpdate() bool { return !c.NoAutoUpdate && !c.LANOnly }

func (s *Store) save() error {
	data, _ := json.MarshalIndent(s.cfg, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Friends = append([]Friend(nil), s.cfg.Friends...)
	for i := range c.Friends {
		if c.Friends[i].Share != nil {
			sh := *c.Friends[i].Share
			sh.Ignore = append([]string(nil), sh.Ignore...)
			c.Friends[i].Share = &sh
		}
	}
	if s.cfg.Relay != nil {
		r := *s.cfg.Relay
		c.Relay = &r
	}
	return c
}

func (s *Store) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	backup := s.cfg
	backup.Friends = append([]Friend(nil), s.cfg.Friends...)
	if err := fn(&s.cfg); err != nil {
		s.cfg = backup
		return err
	}
	if err := s.save(); err != nil {
		s.cfg = backup
		return err
	}
	return nil
}

func (s *Store) FriendByKey(key string) (Friend, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, f := range s.cfg.Friends {
		if f.Key == key {
			if f.Share != nil {
				sh := *f.Share
				f.Share = &sh
			}
			return f, true
		}
	}
	return Friend{}, false
}
