package geo

import (
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
)

const sample = "2950159\tBerlin\tBerlin\t\t52.52437\t13.41053\tP\tPPLC\tDE\t\t16\t\t\t\t3426354\n" +
	"2988507\tParis\tParis\t\t48.85341\t2.3488\tP\tPPLC\tFR\t\t11\t\t\t\t2138551\n" +
	"6618622\tParis 04 Hôtel-de-Ville\tParis 04\t\t48.8541\t2.3502\tP\tPPLX\tFR\t\t11\t\t\t\t0\n" +
	"6618613\tParis 16 Passy\tParis 16\t\t48.8603\t2.2620\tP\tPPL\tFR\t\t11\t\t\t\t159386\n" +
	"2970153\tVersailles\tVersailles\t\t48.80359\t2.13424\tP\tPPLA2\tFR\t\t11\t\t\t\t85416\n" +
	"2147714\tSydney\tSydney\t\t-33.86785\t151.20732\tP\tPPLA\tAU\t\t02\t\t\t\t4627345\n" +
	"2142921\tZetland\tZetland\t\t-33.90801\t151.20761\tP\tPPL\tAU\t\t02\t\t\t\t12622\n" +
	"4031574\tSuva\tSuva\t\t-18.14161\t178.44149\tP\tPPLC\tFJ\t\t\n" +
	"broken line\n"

func TestGeocoderLookup(t *testing.T) {
	g, err := ParseGeoNames(strings.NewReader(sample), 50)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := g.Lookup(52.50, 13.45) // a few km from Berlin center
	if !ok || p.City != "Berlin" || p.Country != "Germany" || p.DistanceKm > 5 {
		t.Errorf("berlin: %+v %v", p, ok)
	}
	if p, ok := g.Lookup(48.8541, 2.3502); !ok || p.City != "Paris" || p.District != "Paris 04 Hôtel-de-Ville" { // right on a district point
		t.Errorf("district should resolve to city: %+v", p)
	}
	// A big district (159k people) still reports its city.
	if p, _ := g.Lookup(48.8605, 2.2625); p.City != "Paris" || p.District != "Paris 16 Passy" {
		t.Errorf("passy: %+v", p)
	}
	// A suburb inside the big city's reach.
	if p, _ := g.Lookup(-33.9080, 151.2076); p.City != "Sydney" || p.Country != "Australia" || p.District != "Zetland" {
		t.Errorf("zetland: %+v", p)
	}
	// A separate town beyond the city's reach keeps its own name.
	if p, _ := g.Lookup(48.8040, 2.1340); p.City != "Versailles" || p.District != "" {
		t.Errorf("versailles: %+v", p)
	}
	// The city itself has no district.
	if p, _ := g.Lookup(52.52, 13.41); p.City != "Berlin" || p.District != "" {
		t.Errorf("berlin center: %+v", p)
	}
	if p, ok := g.Lookup(-18.1, -179.9); ok { // near Suva across the antimeridian? ~180km -> none
		t.Errorf("expected no city within 50km, got %+v", p)
	}
	g.maxKm = 500
	if p, ok := g.Lookup(-18.1, -179.9); !ok || p.City != "Suva" {
		t.Errorf("antimeridian: %+v %v", p, ok)
	}
	if _, ok := g.Lookup(0, -30); ok { // mid-Atlantic
		t.Error("ocean point matched a city")
	}
}

// The k-d tree must agree with brute force.
func TestGeocoderMatchesBruteForce(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		b.WriteString("1\tc")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\t\t\t")
		b.WriteString(strconv.FormatFloat(r.Float64()*180-90, 'f', 5, 64))
		b.WriteString("\t")
		b.WriteString(strconv.FormatFloat(r.Float64()*360-180, 'f', 5, 64))
		b.WriteString("\tP\tPPL\tUS\n")
	}
	g, err := ParseGeoNames(strings.NewReader(b.String()), 1e9)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		q := toXYZ(r.Float64()*180-90, r.Float64()*360-180)
		_, got := g.nearest(q)
		want := math.Inf(1)
		for _, c := range g.nodes {
			want = math.Min(want, dist2(q, c.xyz))
		}
		if math.Abs(got-want) > 1e-12 {
			t.Fatalf("query %d: kd=%v brute=%v", i, got, want)
		}
		// Range search finds exactly the brute-force set.
		lim := kmToChord2(1500)
		n := 0
		g.within(q, lim, func(*city, float64) { n++ })
		wantN := 0
		for _, c := range g.nodes {
			if dist2(q, c.xyz) <= lim {
				wantN++
			}
		}
		if n != wantN {
			t.Fatalf("query %d: within found %d, brute %d", i, n, wantN)
		}
	}
}

func TestTimezoneAt(t *testing.T) {
	cases := map[[2]float64]string{
		{52.52, 13.405}:   "Europe/Berlin",
		{40.7306, -73.93}: "America/New_York",
		{-33.86, 151.2}:   "Australia/Sydney",
	}
	for c, want := range cases {
		if got := TimezoneAt(c[0], c[1]); got != want {
			t.Errorf("%v: got %q want %q", c, got, want)
		}
	}
}

func TestInterpolate(t *testing.T) {
	t0 := time.Date(2023, 5, 14, 10, 0, 0, 0, time.UTC)
	ip := NewInterpolator([]Fix{
		{T: t0.Add(2 * time.Hour), Lat: 10, Lon: 10},
		{T: t0, Lat: 0, Lon: 0},
		{T: t0.Add(30 * 24 * time.Hour), Lat: 50, Lon: 50},
	}, 6*time.Hour)

	g, ok := ip.Estimate(t0.Add(time.Hour)) // halfway
	if !ok || math.Abs(g.Lat-5) > 1e-9 || math.Abs(g.Lon-5) > 1e-9 || g.Before == nil || g.After == nil {
		t.Errorf("midpoint: %+v %v", g, ok)
	}
	g, ok = ip.Estimate(t0.Add(5 * time.Hour)) // only "before" within window
	if !ok || g.Lat != 10 || g.After != nil || g.Confidence >= 0.5 {
		t.Errorf("one-sided: %+v %v", g, ok)
	}
	if _, ok := ip.Estimate(t0.Add(10 * 24 * time.Hour)); ok {
		t.Error("estimate outside window")
	}
	if v := lerpLon(170, -170, 0.5); math.Abs(math.Abs(v)-180) > 1e-9 {
		t.Errorf("antimeridian lerp: %v", v)
	}
}

func TestSearch(t *testing.T) {
	g, _ := ParseGeoNames(strings.NewReader(sample), 50)
	m := g.Search("par", 5)
	if len(m) != 3 || m[0].Name != "Paris" || m[0].Country != "France" || math.Abs(m[0].Lat-48.85341) > 1e-4 || math.Abs(m[0].Lon-2.3488) > 1e-4 {
		t.Fatalf("%+v", m)
	}
	if m[1].Name != "Paris 16 Passy" { // more people than the 04 district
		t.Fatalf("order %+v", m)
	}
	if m := g.Search("PARIS 04", 5); len(m) != 1 { // case-insensitive, ASCII name too
		t.Fatalf("%+v", m)
	}
	if len(g.Search("", 5)) != 0 || len(g.Search("zzz", 5)) != 0 {
		t.Fatal("empty/unknown query")
	}
}
