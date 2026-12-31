package storage

import (
	"context"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
)

// KindNAS is a shared folder. A draft for one is a folder like any other, but
// what can be given away of it is not.
const KindNAS = "nas"

// Near is where storage is, as far as a login for somebody else would be in the
// same place. Kind is empty where Spareshelf cannot tell.
type Near struct {
	Kind     string `json:"kind"`
	Host     string `json:"host,omitempty"`
	Port     string `json:"port,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Region   string `json:"region,omitempty"`
}

// NearTo reads that off the settings of a repository. It connects to nothing.
func NearTo(ctx context.Context, r config.Repo) Near {
	if folder := r.Folder(); folder != "" {
		if strings.HasPrefix(folder, `\\`) {
			return Near{Kind: KindNAS}
		}
		return Near{Kind: KindFolder}
	}
	repo := &restic.Repo{URL: r.URL, Options: r.Options}
	var ssh remote.SSH
	switch config.BackendOf(r.URL) {
	case "s3":
		at, _ := s3To(repo) // which only misses the key
		return Near{Kind: KindS3, Endpoint: strings.TrimPrefix(at.Endpoint, "https://"), Region: at.Region}
	case "sftp":
		at, err := sshTo(repo)
		if err != nil {
			return Near{}
		}
		ssh = at.SSH
	default:
		if r.Host == "" {
			return Near{}
		}
		ssh.Args = []string{r.Host} // the server that answers for it, by its name in ssh's settings
	}
	host, port, _, err := ssh.Settled(ctx)
	if err != nil {
		return Near{}
	}
	return onServerAt(host, port)
}

func onServerAt(host, port string) Near {
	if strings.HasSuffix(strings.ToLower(host), boxHost) {
		return Near{Kind: KindHetzner} // its address is made from the user name
	}
	return Near{Kind: KindSFTP, Host: host, Port: port}
}
