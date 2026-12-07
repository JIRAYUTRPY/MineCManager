// Package pluginmeta reads what a Bukkit/Paper plugin JAR declares about itself: its name and the
// plugins it needs (plugin.yml depend/softdepend, or paper-plugin.yml dependencies.server).
package pluginmeta

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"

	"gopkg.in/yaml.v3"
)

// Meta is a plugin's declared name and dependencies. Depend must be installed for the plugin to
// load; SoftDepend is optional.
type Meta struct {
	Name       string
	Depend     []string
	SoftDepend []string
}

// Read parses the descriptor inside a plugin JAR. paper-plugin.yml wins over plugin.yml when both
// exist, as on Paper. A JAR with neither (e.g. a Fabric mod) is an error.
func Read(jar []byte) (Meta, error) {
	z, err := zip.NewReader(bytes.NewReader(jar), int64(len(jar)))
	if err != nil {
		return Meta{}, errors.New("not a JAR")
	}
	files := map[string]*zip.File{}
	for _, f := range z.File {
		files[f.Name] = f
	}
	if f := files["paper-plugin.yml"]; f != nil {
		var p struct {
			Name         string `yaml:"name"`
			Dependencies struct {
				Server map[string]struct {
					Required *bool `yaml:"required"`
				} `yaml:"server"`
			} `yaml:"dependencies"`
		}
		if err := decode(f, &p); err != nil {
			return Meta{}, err
		}
		m := Meta{Name: p.Name}
		for name, d := range p.Dependencies.Server {
			// Paper: a server dependency is required unless it says required: false.
			if d.Required == nil || *d.Required {
				m.Depend = append(m.Depend, name)
			} else {
				m.SoftDepend = append(m.SoftDepend, name)
			}
		}
		return m, nil
	}
	if f := files["plugin.yml"]; f != nil {
		var p struct {
			Name       string   `yaml:"name"`
			Depend     []string `yaml:"depend"`
			SoftDepend []string `yaml:"softdepend"`
		}
		if err := decode(f, &p); err != nil {
			return Meta{}, err
		}
		return Meta{Name: p.Name, Depend: p.Depend, SoftDepend: p.SoftDepend}, nil
	}
	return Meta{}, errors.New("no plugin.yml or paper-plugin.yml")
}

func decode(f *zip.File, v any) error {
	if f.UncompressedSize64 > 1<<20 {
		return errors.New("plugin descriptor too large")
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(b, v); err != nil {
		return errors.New("invalid plugin descriptor: " + err.Error())
	}
	return nil
}
