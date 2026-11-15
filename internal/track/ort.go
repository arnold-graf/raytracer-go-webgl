package track

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

// ORTVersion is the ONNX Runtime release the onnxruntime_go binding's C
// headers match. tools/clayface/fetch_models.sh downloads it.
const ORTVersion = "1.31.0"

// ortLibRel is where fetch_models.sh unpacks the runtime, relative to the
// repo root.
var ortLibRel = filepath.Join("third_party", "onnxruntime-osx-arm64-"+ORTVersion, "lib", "libonnxruntime."+ORTVersion+".dylib")

// ModelDir is where the converted models live, relative to the repo root.
var ModelDir = filepath.Join("assets", "models", "face")

var (
	ortOnce sync.Once
	ortErr  error
)

// InitRuntime loads the ONNX Runtime shared library once per process: from
// $CLAYFACE_ORT_LIB if set, else from third_party under the working
// directory or one of its parents.
func InitRuntime() error {
	ortOnce.Do(func() {
		lib := os.Getenv("CLAYFACE_ORT_LIB")
		if lib == "" {
			p, err := findUp(ortLibRel)
			if err != nil {
				ortErr = fmt.Errorf("onnxruntime %s not found (run tools/clayface/fetch_models.sh, or set CLAYFACE_ORT_LIB): %w", ORTVersion, err)
				return
			}
			lib = p
		}
		ort.SetSharedLibraryPath(lib)
		if err := ort.InitializeEnvironment(ort.WithLogLevelError()); err != nil {
			ortErr = fmt.Errorf("onnxruntime %s: %w", lib, err)
		}
	})
	return ortErr
}

// ModelPath resolves a model file in ModelDir under the working directory or
// one of its parents.
func ModelPath(name string) (string, error) {
	p, err := findUp(filepath.Join(ModelDir, name))
	if err != nil {
		return "", fmt.Errorf("model %s not found (run tools/clayface/fetch_models.sh): %w", name, err)
	}
	return p, nil
}

func findUp(rel string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, rel)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New(rel)
		}
		dir = parent
	}
}

// Provider selects where inference runs.
type Provider int

const (
	// CPU is ONNX Runtime's default execution provider.
	CPU Provider = iota
	// CoreML hands supported subgraphs to Core ML (GPU / Neural Engine).
	CoreML
)

// ParseProvider reads a -provider flag value.
func ParseProvider(s string) (Provider, error) {
	switch s {
	case "cpu":
		return CPU, nil
	case "coreml":
		return CoreML, nil
	}
	return 0, fmt.Errorf("unknown provider %q (cpu or coreml)", s)
}

func (p Provider) String() string {
	if p == CoreML {
		return "coreml"
	}
	return "cpu"
}

// net is one model with its input and output tensors allocated once; Run
// reads the input slices and fills the output slices in place.
type net struct {
	sess    *ort.AdvancedSession
	inputs  []*ort.Tensor[float32]
	outputs []*ort.Tensor[float32]
}

type tensorSpec struct {
	name  string
	shape []int64
}

func newNet(model string, prov Provider, threads int, in, out []tensorSpec) (*net, error) {
	if err := InitRuntime(); err != nil {
		return nil, err
	}
	path, err := ModelPath(model)
	if err != nil {
		return nil, err
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer opts.Destroy()
	if threads > 0 {
		if err := opts.SetIntraOpNumThreads(threads); err != nil {
			return nil, err
		}
	}
	if prov == CoreML {
		if err := opts.AppendExecutionProviderCoreMLV2(map[string]string{"MLComputeUnits": "ALL"}); err != nil {
			return nil, fmt.Errorf("coreml: %w", err)
		}
	}
	n := &net{}
	var inNames, outNames []string
	var inVals, outVals []ort.Value
	for _, s := range in {
		t, err := ort.NewEmptyTensor[float32](ort.NewShape(s.shape...))
		if err != nil {
			n.Destroy()
			return nil, err
		}
		n.inputs = append(n.inputs, t)
		inNames = append(inNames, s.name)
		inVals = append(inVals, t)
	}
	for _, s := range out {
		t, err := ort.NewEmptyTensor[float32](ort.NewShape(s.shape...))
		if err != nil {
			n.Destroy()
			return nil, err
		}
		n.outputs = append(n.outputs, t)
		outNames = append(outNames, s.name)
		outVals = append(outVals, t)
	}
	n.sess, err = ort.NewAdvancedSession(path, inNames, outNames, inVals, outVals, opts)
	if err != nil {
		n.Destroy()
		return nil, fmt.Errorf("%s: %w", model, err)
	}
	return n, nil
}

func (n *net) Run() error { return n.sess.Run() }

func (n *net) Destroy() {
	if n.sess != nil {
		n.sess.Destroy()
		n.sess = nil
	}
	for _, t := range n.inputs {
		t.Destroy()
	}
	for _, t := range n.outputs {
		t.Destroy()
	}
	n.inputs, n.outputs = nil, nil
}

// ModelHashes reads ModelDir's SHA256SUMS (file name -> SHA-256), for a
// take's meta.json.
func ModelHashes() map[string]string {
	p, err := ModelPath("SHA256SUMS")
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			out[f[1]] = f[0]
		}
	}
	return out
}
