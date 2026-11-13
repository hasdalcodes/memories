package finder

import (
	"math"
	"path"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"memories/pkg/pluginapi"
)

// Strictness limits (Hamming distance of 64-bit hashes).
const (
	DefaultDistance = 8
	MaxDistance     = 16
	maxNeighbours   = 200 // per photo, nearest first (bounds work on plain images)
)

// Photo is a hashed photo.
type Photo struct {
	pluginapi.MediaInfo
	Hash uint64
}

type pair struct{ a, b int64 }

func mkPair(a, b int64) pair {
	if a > b {
		a, b = b, a
	}
	return pair{a, b}
}

// Member is one photo of a group, compared with the group's keeper.
type Member struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Folder      string   `json:"folder"`
	Mime        string   `json:"mime"`
	Size        int64    `json:"size"`
	Width       int      `json:"width"`
	Height      int      `json:"height"`
	TakenUTC    int64    `json:"taken_utc"`
	TakenLocal  string   `json:"taken_local"`
	DateSource  string   `json:"date_source"`
	Uncertain   bool     `json:"date_uncertain"`
	HasGPS      bool     `json:"has_gps"`
	GPSSource   string   `json:"gps_source"`
	Camera      string   `json:"camera"`
	Distance    int      `json:"distance"`          // bits differing from the keeper
	Seconds     *int64   `json:"seconds,omitempty"` // capture time apart from the keeper
	Meters      *float64 `json:"meters,omitempty"`  // distance from the keeper's location
	Identical   bool     `json:"identical"`         // same file content as the keeper
	ReadOnly    string   `json:"read_only,omitempty"`
	Keeper      bool     `json:"keeper"`
	EditedCopy  bool     `json:"edited_copy"`
	qualityRank int
}

// Group is a keeper and the photos that look like it.
type Group struct {
	Key     int64    `json:"key"` // the suggested keeper's id
	Keep    int64    `json:"keep"`
	Score   float64  `json:"score"` // higher = more surely duplicates
	Badges  []string `json:"badges"`
	Members []Member `json:"members"`
}

// Suggested is the default clean-up of the group: keep the keeper, remove
// every member that can be removed.
func (g Group) Suggested() pluginapi.DuplicateSet {
	s := pluginapi.DuplicateSet{Keep: g.Keep, Remove: []int64{}}
	for _, m := range g.Members {
		if !m.Keeper && m.ReadOnly == "" {
			s.Remove = append(s.Remove, m.ID)
		}
	}
	return s
}

var editRE = regexp.MustCompile(`-edit(?: \(\d+\))?$`)

func isEditedCopy(p string) bool {
	base := path.Base(p)
	return editRE.MatchString(strings.TrimSuffix(base, path.Ext(base)))
}

func formatRank(mime string) int {
	switch {
	case strings.HasPrefix(mime, "image/x-"): // RAW
		return 3
	case strings.Contains(mime, "heic"), strings.Contains(mime, "heif"):
		return 2
	}
	return 1
}

func cameraDetails(p Photo) int {
	n := 0
	if p.DateSource == "exif" && !p.DateUncertain {
		n++
	}
	if p.GPSSource == "exif" {
		n++
	}
	return n
}

// better reports whether a should be kept rather than b: higher resolution,
// an original over an edited copy, RAW/HEIC over JPEG, a larger file,
// camera date/location, then the older file.
func better(a, b Photo) bool {
	if pa, pb := a.Width*a.Height, b.Width*b.Height; pa != pb {
		return pa > pb
	}
	if ea, eb := isEditedCopy(a.Path), isEditedCopy(b.Path); ea != eb {
		return !ea
	}
	if fa, fb := formatRank(a.Mime), formatRank(b.Mime); fa != fb {
		return fa > fb
	}
	if a.Size != b.Size {
		return a.Size > b.Size
	}
	if ca, cb := cameraDetails(a), cameraDetails(b); ca != cb {
		return ca > cb
	}
	if a.Mtime != b.Mtime {
		return a.Mtime < b.Mtime
	}
	return a.ID < b.ID
}

type neighbour struct {
	idx  int
	dist int
}

// neighbours finds, for every photo, the others within maxDist (at most
// maxNeighbours, nearest first). Brute force over all pairs, in parallel:
// 50k photos are ~1.25e9 XOR+popcounts.
func neighbours(ps []Photo, maxDist int) [][]neighbour {
	n := len(ps)
	hashes := make([]uint64, n)
	for i, p := range ps {
		hashes[i] = p.Hash
	}
	out := make([][]neighbour, n)
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	next := make(chan int, 64)
	for range workers {
		wg.Go(func() {
			for i := range next {
				hi := hashes[i]
				var nb []neighbour
				for j, hj := range hashes {
					if j != i {
						if d := Distance(hi, hj); d <= maxDist {
							nb = append(nb, neighbour{j, d})
						}
					}
				}
				if len(nb) > maxNeighbours {
					sort.Slice(nb, func(a, b int) bool { return nb[a].dist < nb[b].dist })
					nb = nb[:maxNeighbours]
				}
				out[i] = nb
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

// BuildGroups groups look-alike photos around keepers. Photos are taken in
// keeper order (best first); each unassigned photo with unassigned
// look-alikes within maxDist becomes a keeper and takes those look-alikes
// that aren't marked "not duplicates" with it. So every member is close to
// its keeper, and there are no chains.
func BuildGroups(ps []Photo, maxDist int, dismissed map[pair]bool) []Group {
	return buildGroups(ps, maxDist, dismissed, neighbours(ps, maxDist))
}

// buildGroups is BuildGroups with the neighbours already found (for any
// distance ≥ maxDist).
func buildGroups(ps []Photo, maxDist int, dismissed map[pair]bool, nb [][]neighbour) []Group {
	order := make([]int, len(ps))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return better(ps[order[a]], ps[order[b]]) })
	rank := make([]int, len(ps))
	for r, i := range order {
		rank[i] = r
	}
	assigned := make([]bool, len(ps))
	var groups []Group
	for _, k := range order {
		if assigned[k] {
			continue
		}
		var members []neighbour
		for _, n := range nb[k] {
			if n.dist <= maxDist && !assigned[n.idx] && rank[n.idx] > rank[k] && !dismissed[mkPair(ps[k].ID, ps[n.idx].ID)] {
				members = append(members, n)
			}
		}
		if len(members) == 0 {
			continue
		}
		assigned[k] = true
		g := Group{Key: ps[k].ID, Keep: ps[k].ID, Members: []Member{member(ps[k], ps[k], 0)}}
		g.Members[0].Keeper = true
		for _, n := range members {
			assigned[n.idx] = true
			m := member(ps[n.idx], ps[k], n.dist)
			m.qualityRank = rank[n.idx]
			g.Members = append(g.Members, m)
		}
		sort.SliceStable(g.Members[1:], func(a, b int) bool {
			ma, mb := g.Members[1+a], g.Members[1+b]
			if ma.Distance != mb.Distance {
				return ma.Distance < mb.Distance
			}
			return ma.qualityRank < mb.qualityRank
		})
		g.score()
		groups = append(groups, g)
	}
	sort.SliceStable(groups, func(a, b int) bool { return groups[a].Score > groups[b].Score })
	return groups
}

func member(p, keeper Photo, dist int) Member {
	cam := strings.TrimSpace(p.CameraMake + " " + p.CameraModel)
	m := Member{
		ID: p.ID, Name: path.Base(p.Path), Folder: strings.TrimSuffix(p.RootName+" / "+path.Dir(p.Path), " / ."),
		Mime: p.Mime, Size: p.Size, Width: p.Width, Height: p.Height,
		TakenUTC: p.TakenUTC, TakenLocal: p.TakenLocal, DateSource: p.DateSource, Uncertain: p.DateUncertain,
		HasGPS: p.Lat != nil && p.Lon != nil, GPSSource: p.GPSSource, Camera: cam, Distance: dist,
		Identical:  p.ID != keeper.ID && p.QuickHash != "" && p.QuickHash == keeper.QuickHash && p.Size == keeper.Size,
		ReadOnly:   p.ReadOnly,
		EditedCopy: isEditedCopy(p.Path),
	}
	if p.ID != keeper.ID {
		if p.TakenUTC != 0 && keeper.TakenUTC != 0 {
			s := p.TakenUTC - keeper.TakenUTC
			if s < 0 {
				s = -s
			}
			m.Seconds = &s
		}
		if m.HasGPS && keeper.Lat != nil && keeper.Lon != nil {
			d := haversine(*p.Lat, *p.Lon, *keeper.Lat, *keeper.Lon)
			m.Meters = &d
		}
	}
	return m
}

// score: look-alike first; same time, same place and identical files raise
// it. Badges explain it.
func (g *Group) score() {
	others := g.Members[1:]
	total := 0.0
	allSameMoment, allClose, allSamePlace, anyIdentical, farApart := true, true, true, false, false
	for _, m := range others {
		s := 100 - float64(m.Distance)*4
		switch {
		case m.Seconds == nil:
			allSameMoment, allClose = false, false
		case *m.Seconds <= 2:
			s += 10
		case *m.Seconds <= 600:
			s += 5
			allSameMoment = false
		default:
			allSameMoment, allClose = false, false
			if *m.Seconds > 86400 {
				farApart = true
			}
		}
		switch {
		case m.Meters == nil:
			allSamePlace = false
		case *m.Meters <= 100:
			s += 10
		case *m.Meters <= 1000:
			s += 5
			allSamePlace = false
		default:
			allSamePlace = false
		}
		if m.Identical {
			s += 20
			anyIdentical = true
		}
		total += s
	}
	g.Score = math.Round(total/float64(len(others))*10) / 10
	g.Badges = []string{}
	if anyIdentical {
		g.Badges = append(g.Badges, "identical file")
	}
	switch {
	case allSameMoment:
		g.Badges = append(g.Badges, "same moment")
	case allClose:
		g.Badges = append(g.Badges, "close in time")
	case farApart:
		g.Badges = append(g.Badges, "dates far apart")
	}
	if allSamePlace {
		g.Badges = append(g.Badges, "same place")
	}
}

func haversine(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371000.0
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return math.Round(2 * r * math.Asin(math.Sqrt(a)))
}

// nbCache keeps the last neighbour search per user: moving the strictness
// slider or paging then only regroups.
type nbCache struct {
	mu   sync.Mutex
	byOw map[int64]nbEntry
}

type nbEntry struct {
	key uint64
	nb  [][]neighbour
}

// fingerprint identifies a list of photos and their hashes.
func fingerprint(ps []Photo) uint64 {
	h := uint64(14695981039346656037)
	for _, p := range ps {
		for _, v := range [2]uint64{uint64(p.ID), p.Hash} {
			h ^= v
			h *= 1099511628211
		}
	}
	return h ^ uint64(len(ps))
}

func (c *nbCache) get(owner int64, ps []Photo) [][]neighbour {
	key := fingerprint(ps)
	c.mu.Lock()
	if e, ok := c.byOw[owner]; ok && e.key == key {
		c.mu.Unlock()
		return e.nb
	}
	c.mu.Unlock()
	nb := neighbours(ps, MaxDistance)
	c.mu.Lock()
	if c.byOw == nil {
		c.byOw = map[int64]nbEntry{}
	}
	c.byOw[owner] = nbEntry{key, nb}
	c.mu.Unlock()
	return nb
}
