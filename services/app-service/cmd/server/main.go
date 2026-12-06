package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/generator"
	"github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/schema"

	"sigs.k8s.io/yaml"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8091"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /api/v1/preview", previewHandler)

	fmt.Printf("kubegenic preview server listening on :%s\n", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil {
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
		os.Exit(1)
	}
}

func previewHandler(w http.ResponseWriter, r *http.Request) {
	contentType := r.Header.Get("Content-Type")

	var spec schema.Schema
	var err error

	if contentType == "application/x-yaml" || contentType == "text/yaml" {
		var raw []byte
		raw, err = readBody(r)
		if err == nil {
			err = yaml.Unmarshal(raw, &spec)
		}
	} else {
		err = json.NewDecoder(r.Body).Decode(&spec)
	}

	if err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	gen := generator.NewInMemory()
	if err := gen.Generate(spec); err != nil {
		http.Error(w, fmt.Sprintf("generation failed: %v", err), http.StatusUnprocessableEntity)
		return
	}

	manifests := gen.Manifests()
	if len(manifests) == 0 {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	// Emit ordered: deterministic output for common resource types.
	order := []string{
		"serviceaccount.yaml", "role.yaml", "clusterrole.yaml",
		"rolebinding.yaml", "clusterrolebinding.yaml",
		"configmap", "secret",
		"pvc", "statefulset.yaml", "deployment.yaml", "daemonset.yaml",
		"job.yaml", "cronjob.yaml",
		"service.yaml", "ingress.yaml",
		"hpa.yaml", "pdb.yaml", "networkpolicy.yaml", "servicemonitor.yaml",
	}

	written := map[string]bool{}
	for _, name := range order {
		for k, data := range manifests {
			if !written[k] && (k == name || (len(name) < len(k) && k[:len(name)] == name)) {
				_, _ = w.Write(data)
				written[k] = true
			}
		}
	}
	// Emit any remaining not matched by the ordered list.
	for k, data := range manifests {
		if !written[k] {
			_, _ = w.Write(data)
		}
	}
}

func readBody(r *http.Request) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 512)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return buf, nil
}
