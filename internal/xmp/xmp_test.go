package xmp

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

// A Lightroom-style packet: simple values as attributes, a foreign property
// that must survive, keywords in a Bag.
const lightroom = `<?xpacket begin="` + "\ufeff" + `" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="Adobe XMP Core 7.0">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:crs="http://ns.adobe.com/camera-raw-settings/1.0/"
    xmlns:dc="http://purl.org/dc/elements/1.1/"
   xmp:Rating="4"
   exif:DateTimeOriginal="2021-07-04T18:30:00.12+02:00"
   exif:GPSLatitude="45,45.6000N"
   exif:GPSLongitude="4,50.4000E"
   crs:Exposure2012="+0.50">
   <dc:subject>
    <rdf:Bag>
     <rdf:li>holiday</rdf:li>
     <rdf:li>Lyon &amp; friends</rdf:li>
    </rdf:Bag>
   </dc:subject>
   <dc:title>
    <rdf:Alt>
     <rdf:li xml:lang="fr">Vieux Lyon</rdf:li>
     <rdf:li xml:lang="x-default">Old town</rdf:li>
    </rdf:Alt>
   </dc:title>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>`

func TestReadLightroom(t *testing.T) {
	p, err := Read([]byte(lightroom))
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasTitle || p.Title != "Old town" {
		t.Errorf("title = %q", p.Title)
	}
	if !reflect.DeepEqual(p.Keywords, []string{"holiday", "Lyon & friends"}) {
		t.Errorf("keywords = %q", p.Keywords)
	}
	if p.Date == nil || p.Date.Local != "2021-07-04T18:30:00" || p.Date.Offset != "+02:00" {
		t.Errorf("date = %+v", p.Date)
	}
	if !p.HasGPS || math.Abs(p.Lat-45.76) > 1e-9 || math.Abs(p.Lon-4.84) > 1e-9 {
		t.Errorf("gps = %v %v %v", p.HasGPS, p.Lat, p.Lon)
	}
	if p.HasDescription {
		t.Error("unexpected description")
	}
}

func TestUpdateKeepsForeignProps(t *testing.T) {
	title, desc := "Sunset", "From the hill, <with> \"quotes\""
	kw := []string{"sunset", "été"}
	out, err := Update([]byte(lightroom), Change{
		Title: &title, Description: &desc, Keywords: &kw,
		Date: &Date{Local: "2021-07-05T09:00:00", Offset: "+02:00"},
		GPS:  &[2]float64{-33.8568, 151.2153},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`crs:Exposure2012="+0.50"`, `xmp:Rating="4"`, `<?xpacket end="w"?>`, `x:xmptk="Adobe XMP Core 7.0"`} {
		if !strings.Contains(s, want) {
			t.Errorf("lost %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "Vieux Lyon") || strings.Contains(s, "45,45") || strings.Contains(s, "holiday") {
		t.Errorf("old values left:\n%s", s)
	}
	p, err := Read(out)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != title || p.Description != desc || !reflect.DeepEqual(p.Keywords, kw) {
		t.Errorf("read back %+v", p)
	}
	if p.Date == nil || p.Date.String() != "2021-07-05T09:00:00+02:00" {
		t.Errorf("date %+v", p.Date)
	}
	if math.Abs(p.Lat+33.8568) > 1e-7 || math.Abs(p.Lon-151.2153) > 1e-7 {
		t.Errorf("gps %v %v", p.Lat, p.Lon)
	}

	// Clearing removes; untouched fields stay.
	empty := ""
	none := []string{}
	out2, err := Update(out, Change{Title: &empty, Keywords: &none, ClearGPS: true}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := Read(out2)
	if p2.HasTitle || p2.HasKeywords || p2.HasGPS {
		t.Errorf("not cleared: %+v\n%s", p2, out2)
	}
	if p2.Description != desc || p2.Date == nil {
		t.Errorf("untouched fields lost: %+v", p2)
	}
}

func TestNewPacketAndSidecar(t *testing.T) {
	title := "x"
	for _, o := range []Options{{}, {Sidecar: true}} {
		out, err := Update(nil, Change{Title: &title, Date: &Date{Local: "2020-01-02T03:04:05"}}, o)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "xpacket") == o.Sidecar {
			t.Errorf("sidecar=%v framing wrong:\n%s", o.Sidecar, out)
		}
		p, err := Read(out)
		if err != nil || p.Title != "x" || p.Date.Local != "2020-01-02T03:04:05" || p.Date.Offset != "" {
			t.Errorf("read back %+v %v\n%s", p, err, out)
		}
	}
}

func TestOddPrefixes(t *testing.T) {
	// The dc namespace under another prefix, and "dc" bound to something else.
	in := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><r:RDF xmlns:r="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<r:Description xmlns:d="http://purl.org/dc/elements/1.1/" xmlns:dc="urn:other"><d:subject><r:Bag><r:li>a</r:li></r:Bag></d:subject><dc:subject>keep</dc:subject></r:Description></r:RDF></x:xmpmeta>`
	p, err := Read([]byte(in))
	if err != nil || !reflect.DeepEqual(p.Keywords, []string{"a"}) {
		t.Fatalf("%+v %v", p, err)
	}
	kw := []string{"b"}
	out, err := Update([]byte(in), Change{Keywords: &kw}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<dc:subject>keep</dc:subject>") || !strings.Contains(string(out), "<d:subject><r:Bag><r:li>b</r:li>") {
		t.Errorf("%s", out)
	}
}

func TestCoord(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
	}{{"48,51.504N", 48.8584}, {"2,17,40.2W", -(2 + 17/60.0 + 40.2/3600)}, {"-12.5", -12.5}} {
		got, ok := parseCoord(c.in)
		if !ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s = %v %v", c.in, got, ok)
		}
	}
	if _, ok := parseCoord("abc"); ok {
		t.Error("garbage accepted")
	}
}
