package services

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// DetectRepo guesses a repository's runtime, framework and port from its
// root file names and the contents of the files in detectFiles. Every
// conclusion carries the file (and line, when there is one) it came from,
// so the wizard can show why it thinks so. A guess, not a contract: the
// user can override everything it suggests.
func DetectRepo(fullName, ref string, root []string, files map[string][]byte) *models.RepoDetection {
	d := &models.RepoDetection{Evidence: []models.RepoEvidence{}}
	present := map[string]bool{}
	for _, f := range root {
		present[f] = true
	}
	cite := func(file string, line int) {
		u := fmt.Sprintf("https://github.com/%s/blob/%s/%s", fullName, ref, file)
		if line > 0 {
			u += "#L" + strconv.Itoa(line)
		}
		d.Evidence = append(d.Evidence, models.RepoEvidence{File: file, Line: line, URL: u})
	}

	if present["Dockerfile"] {
		d.Dockerfile = true
		b := files["Dockerfile"]
		if n := lineWithPrefix(b, "FROM "); n > 0 {
			cite("Dockerfile", n)
		} else {
			cite("Dockerfile", 0)
		}
		if port, n := dockerExpose(b); port > 0 {
			d.PortHint = port
			cite("Dockerfile", n)
		}
	}

	// First runtime found wins, in this order: a repo with go.mod and a
	// package.json for its asset build is a Go service.
	switch {
	case present["go.mod"]:
		d.Runtime = "go"
		b := files["go.mod"]
		cite("go.mod", lineWithPrefix(b, "module "))
		for _, fw := range []struct{ mod, name string }{
			{"github.com/gin-gonic/gin", "Gin"},
			{"github.com/labstack/echo", "Echo"},
			{"github.com/gofiber/fiber", "Fiber"},
			{"github.com/go-chi/chi", "chi"},
		} {
			if n := lineContaining(b, fw.mod); n > 0 {
				d.Framework = fw.name
				cite("go.mod", n)
				break
			}
		}
		hintPort(d, 8080)

	case present["package.json"]:
		d.Runtime = "node"
		b := files["package.json"]
		var pkg struct {
			Scripts         map[string]string `json:"scripts"`
			Dependencies    map[string]string `json:"dependencies"`
			DevDependencies map[string]string `json:"devDependencies"`
		}
		_ = json.Unmarshal(b, &pkg)
		for _, fw := range []struct{ dep, name string }{
			{"next", "Next.js"},
			{"nuxt", "Nuxt"},
			{"@nestjs/core", "NestJS"},
			{"@remix-run/node", "Remix"},
			{"express", "Express"},
			{"fastify", "Fastify"},
		} {
			_, dep := pkg.Dependencies[fw.dep]
			_, dev := pkg.DevDependencies[fw.dep]
			if dep || dev {
				d.Framework = fw.name
				cite("package.json", lineContaining(b, `"`+fw.dep+`"`))
				break
			}
		}
		if d.Framework == "" {
			cite("package.json", 0)
		}
		if _, ok := pkg.Scripts["start"]; ok {
			d.StartHint = "npm start"
			cite("package.json", lineContaining(b, `"start"`))
		}
		hintPort(d, 3000)

	case present["requirements.txt"] || present["pyproject.toml"]:
		d.Runtime = "python"
		file := "requirements.txt"
		if !present[file] {
			file = "pyproject.toml"
		}
		b := files[file]
		port := 8000
		found := false
		for _, fw := range []struct {
			pkg, name string
			port      int
		}{
			{"django", "Django", 8000},
			{"fastapi", "FastAPI", 8000},
			{"flask", "Flask", 5000},
		} {
			if n := lineContainingFold(b, fw.pkg); n > 0 {
				d.Framework, port, found = fw.name, fw.port, true
				cite(file, n)
				break
			}
		}
		if !found {
			cite(file, 0)
		}
		hintPort(d, port)

	case present["Gemfile"]:
		d.Runtime = "ruby"
		b := files["Gemfile"]
		if n := lineContaining(b, "rails"); n > 0 {
			d.Framework = "Rails"
			cite("Gemfile", n)
		} else {
			cite("Gemfile", 0)
		}
		hintPort(d, 3000)

	case present["pom.xml"] || present["build.gradle"] || present["build.gradle.kts"]:
		d.Runtime = "java"
		for _, f := range []string{"pom.xml", "build.gradle", "build.gradle.kts"} {
			if present[f] {
				cite(f, 0)
				break
			}
		}
		hintPort(d, 8080)

	case present["composer.json"]:
		d.Runtime = "php"
		cite("composer.json", 0)
		hintPort(d, 8080)
	}
	return d
}

// hintPort sets the framework's usual port unless the Dockerfile already
// said which one it exposes.
func hintPort(d *models.RepoDetection, port int) {
	if d.PortHint == 0 {
		d.PortHint = port
	}
}

// dockerExpose returns the first port an EXPOSE instruction names, and
// its line.
func dockerExpose(b []byte) (int, int) {
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		n++
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || !strings.EqualFold(fields[0], "EXPOSE") {
			continue
		}
		port, _, _ := strings.Cut(fields[1], "/") // "8080/tcp"
		if p, err := strconv.Atoi(port); err == nil && p > 0 && p < 65536 {
			return p, n
		}
	}
	return 0, 0
}

func lineWhere(b []byte, match func(string) bool) int {
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		n++
		if match(sc.Text()) {
			return n
		}
	}
	return 0
}

func lineContaining(b []byte, s string) int {
	return lineWhere(b, func(l string) bool { return strings.Contains(l, s) })
}

func lineContainingFold(b []byte, s string) int {
	s = strings.ToLower(s)
	return lineWhere(b, func(l string) bool { return strings.Contains(strings.ToLower(l), s) })
}

func lineWithPrefix(b []byte, prefix string) int {
	return lineWhere(b, func(l string) bool {
		return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(l)), strings.ToUpper(prefix))
	})
}
