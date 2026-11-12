package vars

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.yaml.in/yaml/v2"
)

type TrackedVarsIterator interface {
	YieldCred(string, string)
}

type Tracker struct {
	// Considering in-parallel steps, a lock is need.
	lock              sync.RWMutex
	interpolatedCreds map[string][]string
}

func NewTracker() *Tracker {
	return &Tracker{
		interpolatedCreds: map[string][]string{},
	}
}

func (t *Tracker) Track(varRef Reference, val any) {
	t.lock.Lock()
	defer t.lock.Unlock()

	t.track(varRef, val)
}

func (t *Tracker) track(varRef Reference, val any) {
	switch v := val.(type) {
	case map[any]any:
		for kk, vv := range v {
			t.track(Reference{
				Path:   varRef.Path,
				Fields: append(slices.Clone(varRef.Fields), kk.(string)),
			}, vv)
		}
	case map[string]any:
		for kk, vv := range v {
			t.track(Reference{
				Path:   varRef.Path,
				Fields: append(slices.Clone(varRef.Fields), kk),
			}, vv)
		}
	case []any:
		for i, vv := range v {
			t.track(Reference{
				Path:   varRef.Path,
				Fields: append(slices.Clone(varRef.Fields), strconv.Itoa(i)),
			}, vv)
		}
	case string:
		t.interpolatedCreds[trackerKey(varRef)] = []string{v}
	case json.Number, float64, int, int64, uint64, bool:
		t.interpolatedCreds[trackerKey(varRef)] = scalarForms(v)
	default:
		// Do nothing
	}
}

func (t *Tracker) IterateInterpolatedCreds(iter TrackedVarsIterator) {
	t.lock.RLock()
	defer t.lock.RUnlock()
	for k, forms := range t.interpolatedCreds {
		for _, form := range forms {
			iter.YieldCred(k, form)
		}
	}
}

func trackerKey(ref Reference) string {
	return strings.Join(append([]string{ref.Path}, ref.Fields...), ".")
}

// scalarForms registers textual forms that may be emitted for a value.
func scalarForms(v any) []string {
	forms := []string{}
	add := func(form string) {
		for _, existing := range forms {
			if existing == form {
				return
			}
		}
		forms = append(forms, form)
	}

	switch value := v.(type) {
	case json.Number:
		add(value.String())
	case float64:
		add(strconv.FormatFloat(value, 'g', -1, 64))
	case int:
		add(strconv.FormatInt(int64(value), 10))
	case int64:
		add(strconv.FormatInt(value, 10))
	case uint64:
		add(strconv.FormatUint(value, 10))
	case bool:
		add(strconv.FormatBool(value))
	}

	yamlBytes, err := yaml.Marshal(v)
	if err != nil {
		return forms
	}
	yamlForm := strings.TrimSuffix(string(yamlBytes), "\n")
	add(yamlForm)

	var decoded any
	if err := yaml.Unmarshal(yamlBytes, &decoded); err != nil {
		return forms
	}
	jsonBytes, err := json.Marshal(decoded)
	if err == nil {
		add(string(jsonBytes))
	}

	var float32Form string
	switch value := v.(type) {
	case float64:
		float32Form = strconv.FormatFloat(value, 'g', -1, 32)
	case json.Number:
		if _, err := value.Int64(); err != nil {
			if floatValue, err := value.Float64(); err == nil {
				float32Form = strconv.FormatFloat(floatValue, 'g', -1, 32)
			}
		}
	}
	switch float32Form {
	case "+Inf":
		float32Form = ".inf"
	case "-Inf":
		float32Form = "-.inf"
	case "NaN":
		float32Form = ".nan"
	}
	if float32Form != "" {
		add(float32Form)
	}

	var floatValue float64
	switch value := v.(type) {
	case json.Number:
		if parsed, err := value.Float64(); err == nil {
			floatValue = parsed
		} else {
			return forms
		}
	case int:
		floatValue = float64(value)
	case int64:
		floatValue = float64(value)
	case uint64:
		floatValue = float64(value)
	case float64:
		floatValue = value
	default:
		return forms
	}
	if floatBytes, err := json.Marshal(floatValue); err == nil {
		add(string(floatBytes))
	}

	return forms
}

type CredVarsTracker struct {
	*Tracker
	CredVars Variables
}

func (t *CredVarsTracker) Get(ref Reference) (any, bool, error) {
	val, found, err := t.CredVars.Get(ref)
	if found {
		t.Tracker.Track(ref, val)
	}
	return val, found, err
}

func (t *CredVarsTracker) List() ([]Reference, error) {
	return t.CredVars.List()
}

// TrackedVarsMap is a TrackedVarsIterator which populates interpolated secrets into a map.
// If there are multiple secrets with the same name, it only keeps the first value.
type TrackedVarsMap map[string]string

func (it TrackedVarsMap) YieldCred(k, v string) {
	_, found := it[k]
	if !found {
		it[k] = v
	}
}
