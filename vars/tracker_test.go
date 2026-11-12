package vars_test

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/concourse/concourse/v8/vars"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type trackedCreds map[string][]string

func (t trackedCreds) YieldCred(key, value string) {
	t[key] = append(t[key], value)
}

var _ = Describe("Tracker", func() {
	It("tracks scalar emitted forms", func() {
		cases := []struct {
			value any
			forms []string
		}{
			{json.Number("13.3750"), []string{"13.3750", "13.375"}},
			{json.Number("1e3"), []string{"1e3", "1000"}},
			{json.Number("-0"), []string{"-0", "0"}},
			{json.Number("99999999999999999999"), []string{"99999999999999999999", "1e+20", "100000000000000000000"}},
			{json.Number("998877665544"), []string{"998877665544"}},
			{json.Number("1.23456789"), []string{"1.23456789", "1.2345679"}},
			{float64(998877665544), []string{"9.98877665544e+11", "998877665544", "9.988777e+11"}},
			{float64(13.375), []string{"13.375"}},
			{float64(1e21), []string{"1e+21"}},
			{math.Copysign(0, -1), []string{"-0", "0"}},
			{int64(42), []string{"42"}},
			{uint64(18446744073709551615), []string{"18446744073709551615", "18446744073709552000"}},
			{json.Number("9007199254740993"), []string{"9007199254740993", "9007199254740992"}},
			{int64(9007199254740993), []string{"9007199254740993", "9007199254740992"}},
			{true, []string{"true"}},
			{int(5), []string{"5"}},
			{false, []string{"false"}},
		}

		tracker := vars.NewTracker()
		want := trackedCreds{}
		for i, testCase := range cases {
			key := "cred.f" + strconv.Itoa(i)
			tracker.Track(vars.Reference{Path: "cred", Fields: []string{"f" + strconv.Itoa(i)}}, testCase.value)
			want[key] = testCase.forms
		}

		got := trackedCreds{}
		tracker.IterateInterpolatedCreds(got)
		Expect(got).To(Equal(want))
	})

	It("stores forms under existing key", func() {
		tracker := vars.NewTracker()
		ref := vars.Reference{Path: "cred", Fields: []string{"pin"}}
		tracker.Track(ref, json.Number("13.3750"))
		tracker.Track(ref, "x")

		got := trackedCreds{}
		tracker.IterateInterpolatedCreds(got)
		Expect(got).To(Equal(trackedCreds{"cred.pin": {"x"}}))
	})

	It("tracks array leaves", func() {
		tracker := vars.NewTracker()
		tracker.Track(vars.Reference{Path: "cred"}, map[string]any{
			"tokens": []any{"tok-A", map[string]any{"k": "v1"}, []any{"deep"}},
			"other":  []any{"s1", "s2"},
		})

		got := trackedCreds{}
		tracker.IterateInterpolatedCreds(got)
		Expect(got).To(Equal(trackedCreds{
			"cred.tokens.0":   {"tok-A"},
			"cred.tokens.1.k": {"v1"},
			"cred.tokens.2.0": {"deep"},
			"cred.other.0":    {"s1"},
			"cred.other.1":    {"s2"},
		}))
	})
})
