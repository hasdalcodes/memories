package e2e

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"memories/internal/testmedia"
)

// Sample library facts (see testmedia.SampleLibrary).
const (
	sampleTotal   = 127
	sample2023    = 30 + 18 + 25 + 12 // Sydney, Melbourne, Paris, Lyon
	sampleParis   = 25
	sampleNoPlace = 2 + 8 + 2 // Melbourne and Home photos without GPS, Unsorted
	sampleGuesses = 2         // Melbourne gaps have located photos within 1 h
)

// TestFlow walks the main path a new user takes: create the first account,
// add a folder, scan, browse, approve an offline map region, open the map,
// filter by the timeline, play a trip and place photos without location.
func TestFlow(t *testing.T) {
	e := start(t, func(dir string) error { _, err := testmedia.SampleLibrary(dir); return err })

	_ = e.step("register first user", func(s *stepT) {
		s.open("")
		s.run("register",
			chromedp.WaitVisible(`#email`),
			chromedp.SendKeys(`#email`, "admin@example.com"),
			chromedp.SendKeys(`#password`, "correct horse battery"),
			chromedp.Click(`button[data-action=register]`),
			chromedp.WaitVisible(`#nav`))
		if !strings.Contains(s.str(`document.querySelector('#nav').textContent`), "Settings") {
			s.Fatal("no Settings link after registering")
		}
	}) && e.step("add folder and scan", func(s *stepT) {
		s.open("#/settings")
		s.run("add folder",
			chromedp.WaitVisible(`.add-root input[aria-label="Folder path"]`),
			chromedp.SendKeys(`.add-root input[aria-label="Folder path"]`, e.lib),
			chromedp.SendKeys(`.add-root input[aria-label="Name"]`, "Demo"),
			chromedp.Click(`.add-root button.primary`))
		s.toast("finished", 90*time.Second)
		if got := s.str(`document.querySelector('main').innerText`); !strings.Contains(got, "Demo") {
			s.Fatalf("folder not listed in settings:\n%s", got)
		}
	}) && e.step("gallery grid", func(s *stepT) {
		s.open("#/gallery")
		s.wait("all items", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sampleTotal)+` items'`, 20*time.Second)
		s.wait("thumbnails to load", `(() => { const im = [...document.querySelectorAll('.tile img')];
		  return im.length > 0 && im.every(i => i.complete && i.naturalWidth > 0) })()`, 30*time.Second)
		if n := s.num(`document.querySelectorAll('.grid-header').length`); n == 0 {
			s.Fatal("no day headers in the grid")
		}
		// Search by place name.
		s.open("#/gallery?q=paris")
		s.wait("Paris results", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sampleParis)+` items'`, 20*time.Second)
		// Viewer with info.
		s.run("open viewer", chromedp.Click(`.tile`, chromedp.NodeVisible), chromedp.WaitVisible(`.viewer`))
		s.eval(`(() => { const i = document.querySelector('.viewer-info'); if (i.hidden) [...document.querySelectorAll('.viewer-bar button')].find(b => b.textContent === 'Info').click() })()`, nil)
		s.wait("place in viewer info", `document.querySelector('.viewer-info')?.innerText.includes('Paris, France')`, 10*time.Second)
		s.run("close viewer", chromedp.KeyEvent(kb.Escape))
		s.wait("viewer closed", `!document.querySelector('.viewer')`, 5*time.Second)
	}) && e.step("gallery timeline", func(s *stepT) {
		s.open("#/gallery")
		s.wait("timeline bars", `document.querySelector('.timeline-strip .chip-btn')`, 20*time.Second)
		s.click(".timeline-strip .chip-btn", "2023")
		s.wait("2023 only", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sample2023)+` items'`, 20*time.Second)
		if h := s.str(`decodeURIComponent(location.hash)`); !strings.Contains(h, "from=2023-01-01") || !strings.Contains(h, "to=2023-12-31") {
			s.Fatalf("range not in the address: %s", h)
		}
		s.click(".timeline-strip .chip-btn", "All time")
		s.wait("all items again", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sampleTotal)+` items'`, 20*time.Second)
	}) && e.step("offline map region", func(s *stepT) {
		s.open("#/settings")
		// The world map downloads by itself on first start (from the fake source).
		s.wait("world map ready", `[...document.querySelectorAll('h3')].find(h => h.textContent === 'World map')?.nextElementSibling?.innerText.includes('Ready')`, 60*time.Second)
		s.wait("suggestions with sizes", `(() => { const cs = [...document.querySelectorAll('.suggestion')];
		  return cs.length > 0 && cs.every(c => !c.textContent.includes('Estimating')) })()`, 60*time.Second)
		s.eval(`(() => { const c = [...document.querySelectorAll('.suggestion')].find(c => c.querySelector('input').value.startsWith('Lyon'));
		  if (!c) throw new Error('no Lyon suggestion: ' + [...document.querySelectorAll('.suggestion input')].map(i => i.value).join(', '));
		  c.querySelector('button.primary').click() })()`, nil)
		s.wait("Lyon region ready", `(() => { const t = document.querySelector('.panel table')?.innerText || '';
		  return /Lyon[^\n]*\n?[^\n]*Ready/.test(t) || [...document.querySelectorAll('tr')].some(r => r.innerText.includes('Lyon') && r.innerText.includes('Ready')) })()`, 60*time.Second)
		var sources map[string]any
		s.eval(`fetch('/api/v1/tiles/sources').then(r => r.json())`, &sources)
		if d, _ := sources["detail"].([]any); len(d) == 0 {
			s.Fatalf("no detail source after download: %v", sources)
		}
		// A Lyon tile at the detail zoom, and one far away (empty).
		if c := s.num(`fetch('/api/v1/tiles/detail-8/8/131/91.mvt').then(r => r.status)`); c != 200 {
			s.Fatalf("Lyon detail tile: HTTP %d", c)
		}
		if c := s.num(`fetch('/api/v1/tiles/detail-8/8/0/0.mvt').then(r => r.status)`); c != 204 {
			s.Fatalf("tile outside the region: HTTP %d, want 204", c)
		}
	}) && e.step("map with trail", func(s *stepT) {
		s.open("#/map")
		s.wait("map loaded with land", `(() => { const m = document.querySelector('.map-canvas')?._map;
		  return m && m.loaded() && m.querySourceFeatures('base', {sourceLayer: 'earth'}).length > 0 })()`, 30*time.Second)
		var apiTrips []map[string]any
		s.eval(`fetch('/api/v1/trips').then(r => r.json())`, &apiTrips)
		visible := 0 // the panel lists trips with located photos
		for _, tr := range apiTrips {
			if n, _ := tr["located"].(float64); n > 0 {
				visible++
			}
		}
		s.wait("trips panel", `document.querySelectorAll('.trip').length > 0`, 10*time.Second)
		if n := s.num(`document.querySelectorAll('.trip').length`); n != visible || n == 0 {
			s.Fatalf("trips panel shows %d trips, API has %d", n, visible)
		}
		var trail float64
		s.eval(`document.querySelector('.map-canvas')._map.getSource('trail').serialize().data.features?.length ?? -1`, &trail)
		if trail == 0 {
			s.Fatal("trail has no lines")
		}
		// Lyon at detail zoom draws from the downloaded region.
		s.eval(`document.querySelector('.map-canvas')._map.jumpTo({center: [4.835, 45.764], zoom: 9})`, nil)
		s.wait("detail tiles", `(() => { const m = document.querySelector('.map-canvas')._map;
		  return m.loaded() && m.querySourceFeatures('detail-8', {sourceLayer: 'earth'}).length > 0 })()`, 30*time.Second)
		s.wait("photo markers", `document.querySelectorAll('.photo-marker').length > 0`, 10*time.Second)
	}) && e.step("map timeline filter", func(s *stepT) {
		s.open("#/map")
		s.wait("map timeline", `document.querySelector('.map-timeline .chip-btn')`, 20*time.Second)
		before := s.num(`document.querySelectorAll('.trip.dim').length`)
		s.click(".map-timeline .chip-btn", "2023")
		s.wait("range in the address", `decodeURIComponent(location.hash).includes('from=2023-01-01')`, 10*time.Second)
		s.wait("trips outside 2023 dimmed", `document.querySelectorAll('.trip.dim').length > `+strconv.Itoa(before), 10*time.Second)
		names := s.str(`[...document.querySelectorAll('.trip:not(.dim) .trip-name')].map(n => n.textContent).join(' | ')`)
		for _, want := range []string{"Sydney", "Paris"} {
			if !strings.Contains(names, want) {
				s.Errorf("trip %s should stay highlighted in 2023; highlighted: %s", want, names)
			}
		}
		if strings.Contains(names, "2024") {
			s.Errorf("2024 trips should be dimmed; highlighted: %s", names)
		}
		// The same range (from the map's address) filters the gallery.
		s.click("#nav a", "Gallery")
		s.wait("gallery keeps the range", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sample2023)+` items'`, 20*time.Second)
		// ... and back: the Map link carries it too; the active link clears it.
		s.click("#nav a", "Map")
		s.wait("map keeps the range", `location.hash.startsWith('#/map?') && decodeURIComponent(location.hash).includes('from=2023-01-01')`, 10*time.Second)
		s.wait("Map link is active", `document.querySelector('#nav a.active')?.textContent === 'Map'`, 5*time.Second)
		s.click("#nav a", "Map")
		s.wait("range cleared", `location.hash === '#/map'`, 10*time.Second)
		s.wait("no trips dimmed", `document.querySelectorAll('.trip').length > 0 && document.querySelectorAll('.trip.dim').length === 0`, 10*time.Second)
	}) && e.step("play trip", func(s *stepT) {
		s.open("#/map")
		s.wait("trips", `[...document.querySelectorAll('.trip-head')].some(b => b.textContent.includes('Paris'))`, 20*time.Second)
		s.click(".trip-head", "Paris")
		s.wait("trip selected", `/trip=\d+/.test(location.hash)`, 10*time.Second)
		s.click(".trip-actions button", "Play")
		s.wait("playback card", `(() => { const c = document.querySelector('.play-card'); return c && !c.hidden && c.querySelector('img') })()`, 10*time.Second)
		counter := regexp.MustCompile(`^(\d+) / (\d+)$`)
		first := s.str(`document.querySelector('.playback .muted').textContent.trim()`)
		m := counter.FindStringSubmatch(first)
		if m == nil || m[2] != strconv.Itoa(sampleParis) {
			s.Fatalf("playback counter %q, want n / %d", first, sampleParis)
		}
		s.wait("playback to advance", `document.querySelector('.playback .muted').textContent.trim() !== `+jsq(first), 15*time.Second)
		s.eval(`document.querySelector('.playback button[aria-label=Pause]')?.click()`, nil)
	}) && e.step("place photos without location", func(s *stepT) {
		s.open("#/map")
		s.wait("map", `document.querySelector('.map-canvas')?._map?.loaded()`, 30*time.Second)
		s.click(".tab", "Without location")
		s.wait("unlocated list", `document.querySelectorAll('.unloc-row').length === `+strconv.Itoa(sampleNoPlace), 10*time.Second)
		s.click(".unloc-tools button", "Accept "+strconv.Itoa(sampleGuesses))
		s.toast("Undo", 10*time.Second)
		s.wait("accepted rows gone", `document.querySelectorAll('.unloc-row').length === `+strconv.Itoa(sampleNoPlace-sampleGuesses), 10*time.Second)
		// Search a place for one photo and confirm.
		s.eval(`document.querySelector('.unloc-row input[type=checkbox]').click()`, nil)
		s.run("search Lyon", chromedp.SendKeys(`.place-search input`, "Lyon"))
		s.wait("place results", `[...document.querySelectorAll('.place-results button')].some(b => b.textContent.includes('Lyon'))`, 10*time.Second)
		s.click(".place-results button", "Lyon")
		s.confirm()
		s.wait("placed row gone", `document.querySelectorAll('.unloc-row').length === `+strconv.Itoa(sampleNoPlace-sampleGuesses-1), 10*time.Second)
		var loc []float64
		s.eval(`fetch('/api/v1/map/points').then(r => r.json()).then(d => d.items.filter(i => i[5] === 2).map(i => [i[1], i[2]]).flat())`, &loc)
		if len(loc) != 2 || loc[0] < 45.7 || loc[0] > 45.8 || loc[1] < 4.8 || loc[1] > 4.9 {
			s.Fatalf("hand-placed photo at %v, want Lyon", loc)
		}
	}) && e.step("share an album and a trip", func(s *stepT) {
		// A second account to share with.
		if c := s.num(`fetch('/api/v1/auth/register', {method: 'POST', headers: {'Content-Type': 'application/json'},
		  body: JSON.stringify({email: 'bob@example.com', password: 'another long password'})}).then(r => r.status)`); c != 201 {
			s.Fatalf("register bob: HTTP %d", c)
		}
		// An album of the Paris photos (made through the API; sharing through the UI).
		albumID := s.num(`fetch('/api/v1/media?city=Paris').then(r => r.json()).then(d => fetch('/api/v1/albums', {method: 'POST',
		  headers: {'Content-Type': 'application/json'}, body: JSON.stringify({name: 'Paris best', media_ids: d.items.map(i => i.id)})}))
		  .then(r => r.json()).then(a => a.id)`)
		s.open("#/albums/" + strconv.Itoa(albumID))
		s.wait("album page", `[...document.querySelectorAll('button')].some(b => b.textContent === 'Share…')`, 10*time.Second)
		s.click("button", "Share…")
		s.wait("share dialog", `document.querySelector('dialog[open] .share-add input')`, 5*time.Second)
		// A wrong address is refused with a message.
		s.run("type unknown email", chromedp.SendKeys(`dialog[open] .share-add input`, "nobody@example.com\r"))
		s.wait("error shown", `document.querySelector('dialog[open] .error:not([hidden])')?.textContent.includes('no account')`, 5*time.Second)
		s.eval(`document.querySelector('dialog[open] .share-add input').value = ''`, nil)
		s.run("type bob", chromedp.SendKeys(`dialog[open] .share-add input`, "bob@example.com\r"))
		s.wait("bob listed", `document.querySelector('dialog[open] .share-list')?.textContent.includes('bob@example.com')`, 5*time.Second)
		s.click("dialog[open] button", "Done")
		s.wait("shared note", `document.querySelector('main').textContent.includes('Shared with 1 person')`, 5*time.Second)

		// The Sydney trip from the map's trips panel.
		s.open("#/map")
		s.wait("trips", `[...document.querySelectorAll('.trip-head')].some(b => b.textContent.includes('Sydney'))`, 20*time.Second)
		s.click(".trip-head", "Sydney")
		s.click(".trip-actions button", "Share…")
		s.wait("share dialog", `document.querySelector('dialog[open] .share-add input')`, 5*time.Second)
		s.run("type bob", chromedp.SendKeys(`dialog[open] .share-add input`, "bob@example.com\r"))
		s.wait("bob listed", `document.querySelector('dialog[open] .share-list')?.textContent.includes('bob@example.com')`, 5*time.Second)
		s.click("dialog[open] button", "Done")
		s.wait("trip marked shared", `document.querySelector('.trip.selected')?.textContent.includes('shared with 1')`, 10*time.Second)
	}) && e.step("recipient browses shares", func(s *stepT) {
		s.run("log out", chromedp.Click(`#logout`), chromedp.WaitVisible(`#email`))
		s.run("log in as bob",
			chromedp.SendKeys(`#email`, "bob@example.com"),
			chromedp.SendKeys(`#password`, "another long password"),
			chromedp.Click(`button[data-action=login]`),
			chromedp.WaitVisible(`#nav`))
		if s.num(`document.querySelectorAll('#toast.show').length`) != 0 {
			s.Fatal("the previous account's message is still shown")
		}
		s.click("#nav a", "Shared")
		s.wait("two shares", `document.querySelectorAll('main .card-link').length === 2`, 10*time.Second)
		if txt := s.str(`document.querySelector('main').innerText`); !strings.Contains(txt, "from admin@example.com") {
			s.Fatalf("owner not shown:\n%s", txt)
		}
		// The album: photos only, no selection, viewer read-only with download.
		s.click("main .card-link", "Paris best")
		s.wait("album photos", `document.querySelector('.browser-status')?.textContent === '`+strconv.Itoa(sampleParis)+` items'`, 20*time.Second)
		if n := s.num(`[...document.querySelectorAll('.tile .check, .select-day')].filter(e => e.offsetParent).length`); n != 0 {
			s.Fatalf("%d selection controls visible on a shared album", n)
		}
		s.run("open viewer", chromedp.Click(`.tile`, chromedp.NodeVisible), chromedp.WaitVisible(`.viewer`))
		s.eval(`(() => { const i = document.querySelector('.viewer-info'); if (i.hidden) [...document.querySelectorAll('.viewer-bar button')].find(b => b.textContent === 'Info').click() })()`, nil)
		s.wait("shared-by info", `document.querySelector('.viewer-info')?.innerText.includes('admin@example.com')`, 10*time.Second)
		if n := s.num(`document.querySelectorAll('.viewer-info input, .viewer-info button').length`); n != 0 {
			s.Fatalf("%d edit controls in a shared photo's info", n)
		}
		if c := s.num(`fetch(document.querySelector('.viewer-bar a[download]').href).then(r => r.headers.get('Content-Disposition').startsWith('attachment') ? r.status : -1)`); c != 200 {
			s.Fatalf("download link: %d", c)
		}
		s.run("close viewer", chromedp.KeyEvent(kb.Escape))
		// Bob's own gallery stays empty.
		s.click("#nav a", "Gallery")
		s.wait("own gallery empty", `document.querySelector('.browser-status')?.textContent.startsWith('No photos yet')`, 10*time.Second)

		// The trip on the map: trail, no trips panel, playback.
		s.open("#/shared")
		s.wait("cards", `document.querySelectorAll('main .card-link').length === 2`, 10*time.Second)
		s.click("main .card-link", "Sydney")
		s.wait("share page", `document.querySelector('.share-head a.tab')`, 10*time.Second)
		s.click(".share-head a.tab", "Map")
		s.wait("shared map", `(() => { const m = document.querySelector('.map-canvas')?._map; return m && m.loaded() && m.getSource('trail') })()`, 30*time.Second)
		s.wait("trail drawn", `document.querySelector('.map-canvas')._map.getSource('trail').serialize().data.features.length > 0`, 10*time.Second)
		if n := s.num(`document.querySelectorAll('.trips-panel, .map-filters').length`); n != 0 {
			s.Fatalf("owner controls on a shared map: %d", n)
		}
		s.wait("playback bar", `!document.querySelector('.playback').hidden`, 10*time.Second)
		s.eval(`document.querySelector('.playback button[aria-label=Play]').click()`, nil)
		s.wait("playing", `/^\d+ \/ 30$/.test(document.querySelector('.playback .muted').textContent.trim()) && !document.querySelector('.play-card').hidden`, 10*time.Second)
		s.eval(`document.querySelector('.playback button[aria-label=Pause]')?.click()`, nil)
	}) && e.step("api token and password change", func(s *stepT) {
		s.open("#/settings")
		s.wait("tokens panel", `document.querySelector('.add-token input')`, 10*time.Second)
		s.run("create token", chromedp.SendKeys(`.add-token input`, "Backup script\r"))
		s.wait("secret shown", `document.querySelector('dialog[open] .token-secret')`, 10*time.Second)
		secret := s.str(`document.querySelector('dialog[open] .token-secret').textContent`)
		s.click("dialog[open] button", "Done")
		s.wait("token listed", `document.querySelector('table.tokens')?.textContent.includes('Backup script')`, 10*time.Second)
		me := `fetch('/api/v1/me', {credentials: 'omit', headers: {Authorization: 'Bearer ' + ` + jsq(secret) + `}}).then(r => r.status)`
		if c := s.num(me); c != 200 {
			s.Fatalf("API with the token: HTTP %d", c)
		}
		// Changing the password signs out everywhere.
		s.run("change password",
			chromedp.SendKeys(`.password-form input[autocomplete=current-password]`, "another long password"),
			chromedp.SendKeys(`.password-form input[aria-label^="New password ("]`, "a third long password"),
			chromedp.SendKeys(`.password-form input[aria-label="New password again"]`, "a third long password"))
		s.click(".password-form button.primary", "Change password")
		s.confirm()
		s.wait("done dialog", `document.querySelector('dialog[open]')?.textContent.includes('Sign in again')`, 10*time.Second)
		s.eval(`document.querySelector('dialog[open] button.primary').click()`, nil)
		s.run("back at login", chromedp.WaitVisible(`#email`))
		if c := s.num(me); c != 401 {
			s.Fatalf("token after password change: HTTP %d", c)
		}
		s.run("log in with the new password",
			chromedp.SendKeys(`#email`, "bob@example.com"),
			chromedp.SendKeys(`#password`, "a third long password"),
			chromedp.Click(`button[data-action=login]`),
			chromedp.WaitVisible(`#nav`))
	})
}

// jsq quotes s as a JS string literal.
func jsq(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`).Replace(s) + "'"
}
