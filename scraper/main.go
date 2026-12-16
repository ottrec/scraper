package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ottrec/scraper/cachelink"
	"github.com/ottrec/scraper/internal/httpcache"
	"github.com/ottrec/scraper/internal/zyte"
	"github.com/ottrec/scraper/schema"
	textpbfmt "github.com/protocolbuffers/txtpbfmt/parser"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	Scrape       = flag.Bool("scrape", false, "parse data from pages")
	ExportProto  = flag.String("export.proto", "", "write proto to this file")
	ExportPB     = flag.String("export.pb", "", "write binpb to this file")
	ExportTextPB = flag.String("export.textpb", "", "write textpb to this file")
	ExportJSON   = flag.String("export.json", "", "write json to this file")
	ExportErrors = flag.String("export.errors", "", "write human-readable non-fatal scrape errors to this file")
	ExportPretty = flag.Bool("export.pretty", false, "prettify output (-json -textpb)")

	Cache              = flag.String("cache", "", "cache pages in the specified directory")
	CachePurgeListing  = flag.Bool("cache.purge.listing", false, "remove cached facility listing")
	CachePurgeFacility = flag.Bool("cache.purge.facility", false, "remove cached facility pages")
	CachePurgeGeocode  = flag.Bool("cache.purge.geocode", false, "remove cached geocoding data")

	Fetch     = flag.Bool("fetch", false, "fetch uncached pages")
	FetchZyte = flag.Int("fetch.zyte", 0, "use zyte, allowing the specified number of paid requests (set ZYTE_APIKEY)")

	Geocodio = flag.Bool("geocodio", false, "use geocodio for geocoding (set GEOCODIO_APIKEY)")

	ScraperSecret  = os.Getenv("OTTCA_SCRAPER_SECRET")
	GeocodioAPIKey = os.Getenv("GEOCODIO_APIKEY")
	ZyteAPIKey     = os.Getenv("ZYTE_APIKEY")

	// will never affect contents of dataset itself, only debug output/logs
	// (currently used for expanding cachelinks in -export.errors)
	ArchiveURL  = os.Getenv("OTTREC_WEBARCHIVE")           // base URL
	ArchiveDate = os.Getenv("OTTREC_WEBARCHIVE_CACHEDATE") // cache commit date (unix seconds)
)

func defaultUserAgent() string {
	var ua strings.Builder
	ua.WriteString("ottawa-rec-scraper-bot/0.1")
	if ghRepo := os.Getenv("GITHUB_REPOSITORY"); ghRepo != "" {
		ghHost := cmp.Or(os.Getenv("GITHUB_SERVER_URL"), "https://github.com")
		if _, x, ok := strings.Cut(ghHost, "://"); ok {
			ghHost = x
		}
		ua.WriteString(" (")
		ua.WriteString(ghHost)
		ua.WriteString("/")
		ua.WriteString(ghRepo)
		ua.WriteString(")")
	} else {
		ua.WriteString(" (dev)")
	}
	return ua.String()
}

func main() {
	flag.Parse()

	if b, _ := strconv.ParseBool(os.Getenv("OTTREC_DEBUG_HTTP")); b {
		next := http.DefaultTransport
		http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			fmt.Println()
			fmt.Println()
			fmt.Println()
			buf, err := httputil.DumpRequestOut(r, true)
			if err != nil {
				return nil, err
			}
			os.Stdout.Write(buf)
			fmt.Println()
			resp, err := next.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			buf, err = httputil.DumpResponse(resp, true)
			if err != nil {
				return nil, err
			}
			os.Stdout.Write(buf)
			fmt.Println()
			fmt.Println()
			fmt.Println()
			return resp, nil
		})
	}

	// use zyte for some requests
	if *FetchZyte > 0 {
		next := &zyte.Transport{
			APIKey: ZyteAPIKey,
			Limit:  zyte.FixedLimit(*FetchZyte),
			Retry: func(ctx context.Context, tries, code int) bool {
				if tries >= 3 {
					return false
				}
				slog.Warn("zyte temporary error, retrying in a second")
				return true
			},
			FollowRedirect: true,
			Next:           http.DefaultTransport,
		}
		http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			if matchDomain(".ottawa.ca", r.URL) {
				r2 := *r
				r2.Header = r.Header.Clone()
				r2.Header.Del("User-Agent")
				r2.Header.Del("Cookie")
				r2.Header.Del("X-Scraper-Secret")
				r = &r2
				return next.RoundTrip(r)
			}
			return next.Next.RoundTrip(r)
		})
	}

	// apply rate limits if not cached
	http.DefaultTransport = rateLimitRoundTripper(http.DefaultTransport, ".ottawa.ca", rate.NewLimiter(rate.Every(time.Second*2), 1))
	http.DefaultTransport = rateLimitRoundTripper(http.DefaultTransport, "api.geocod.io", rate.NewLimiter(rate.Every(time.Minute/1000), 1))

	// cache responses
	redactor := new(httpcache.Redactor)
	cache := &httpcache.Transport{
		Path:             *Cache,
		Fallback:         !*Fetch, // for backwards compat with old caches
		RequestRedactor:  redactor,
		ResponseRedactor: redactor,
	}
	if *Fetch {
		cache.Next = http.DefaultTransport
	}
	http.DefaultTransport = cache

	// add secrets
	if ScraperSecret != "" {
		header := "X-Scraper-Secret"
		http.DefaultTransport = headerRoundTripper(http.DefaultTransport, ".ottawa.ca", header, ScraperSecret)
		redactor.RedactRequestHeader(header, 4)
	}
	if GeocodioAPIKey != "" {
		header := "Authorization"
		http.DefaultTransport = headerRoundTripper(http.DefaultTransport, "api.geocod.io", header, "Bearer "+GeocodioAPIKey)
		redactor.RedactRequestHeader(header, 4)
	}

	// add user agent
	if ua := defaultUserAgent(); ua != "" {
		http.DefaultTransport = headerRoundTripper(http.DefaultTransport, "", "User-Agent", ua)
	}

	// set up the default http client
	http.DefaultClient.Transport = http.DefaultTransport
	http.DefaultClient.Jar, _ = cookiejar.New(nil)

	if err := run(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

const (
	CacheCategoryListing  = "listing"
	CacheCategoryFacility = "facility"
	CacheCategoryGeocode  = "geocode"
)

func run(ctx context.Context) error {
	if *Cache != "" {
		slog.Info("using cache dir", "path", *Cache)
		if err := os.Mkdir(*Cache, 0777); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("create cache dir: %w", err)
		}
		if err := os.WriteFile(filepath.Join(*Cache, ".gitattributes"), []byte("* -text\n"), 0666); err != nil { // no line ending conversions
			return fmt.Errorf("write cache dir gitattributes: %w", err)
		}
		var purge []string
		if *CachePurgeListing {
			slog.Info("purging cached facility listing")
			purge = append(purge, CacheCategoryListing)
		}
		if *CachePurgeFacility {
			slog.Info("purging cached facility pages")
			purge = append(purge, CacheCategoryFacility)
		}
		if *CachePurgeGeocode {
			slog.Info("purging cached geocoding data")
			purge = append(purge, CacheCategoryGeocode)
		}
		if err := httpcache.Purge(*Cache, purge...); err != nil {
			return fmt.Errorf("purge cache: %w", err)
		}
	}
	if *Fetch {
		slog.Info("will fetch data", "ua", defaultUserAgent())
	} else {
		if *Cache == "" {
			slog.Warn("no cache dir specified")
		}
		slog.Info("only using cached data")
	}
	if *Scrape {
		slog.Info("will parse data")
	} else {
		slog.Info("will not parse data")
	}
	if !*Geocodio {
		slog.Info("will geocode addresses with geocodio")
	} else {
		slog.Warn("will not geocode addresses")
	}
	if *FetchZyte > 0 {
		slog.Info("will fetch data using zyte", "limit", *FetchZyte)
	} else if ScraperSecret != "" {
		slog.Info("will fetch data using scraper secret")
	}
	var (
		data       schema.Data_builder
		geoAttrib  = map[string]struct{}{}
		listing    = "https://ottawa.ca/en/recreation-and-parks/facilities/place-listing"
		cur        = listing
		facilities int
	)
	for cur != "" {
		doc, _, err := fetchPage(ctx, CacheCategoryListing, cur)
		if err != nil {
			return err
		}

		listingPage, err := extractListingPage(doc)
		if err != nil {
			return err
		}

		for _, place := range listingPage.Items {
			var (
				name    = normalizeText(place.Name, false, false)
				address = normalizeText(place.Address, true, false)
			)

			var facility schema.Facility_builder
			facility.Name = name
			facility.Address = address
			facility.Source = schema.Source_builder{
				Url: place.URL.String(),
			}.Build()
			facilities++

			if lat, lng, ok := manualGeocode(name, address); ok {
				facility.XLnglat = schema.LngLat_builder{
					Lat: float32(lat),
					Lng: float32(lng),
				}.Build()
				geoAttrib["© Patrick Gaskin."] = struct{}{}
				// still geocode it for future reference
				if *Geocodio {
					if _, _, _, _, err := geocode(ctx, address); err != nil {
						slog.Warn("failed to geocode place", "name", name, "address", address, "error", err)
					}
				}
				slog.Info("using manual geocoding result")
			} else if !*Geocodio {
				// skip geocoding
			} else if lng, lat, attrib, hasLngLat, err := geocode(ctx, address); err != nil {
				slog.Warn("failed to geocode place", "name", name, "address", address, "error", err)
				facility.XErrors = append(facility.XErrors, fmt.Sprintf("failed to resolve address: %v", err))
			} else if hasLngLat {
				facility.XLnglat = schema.LngLat_builder{
					Lat: float32(lat),
					Lng: float32(lng),
				}.Build()
				if attrib != "" {
					geoAttrib[attrib] = struct{}{}
				}
			}

			doc, date, err := fetchPage(ctx, CacheCategoryFacility, place.URL.String())
			if err != nil {
				slog.Warn("failed to fetch place", "name", name, "error", err)
				facility.XErrors = append(facility.XErrors, fmt.Sprintf("failed to fetch data: %v", err))
				data.Facilities = append(data.Facilities, facility.Build())
				continue
			}
			slog.Info("got place", "name", name)
			if !date.IsZero() {
				facility.Source.SetXDate(timestamppb.New(date))
			}
			if !*Scrape {
				continue
			}

			loc := ref{Path: place.URL.EscapedPath()}
			page, err := extractFacilityPage(doc)
			if err != nil {
				if tmp, err := url.Parse(cur); err == nil && !strings.EqualFold(doc.Url.Hostname(), tmp.Hostname()) {
					switch doc.Url.Hostname() {
					case "meridiancentrepointe.com", "shenkmanarts.ca":
						data.Facilities = append(data.Facilities, facility.Build())
						continue // ignore
					}
					err = fmt.Errorf("facility page %q is not a City of Ottawa webpage", doc.Url)
				}
			}
			facility.Description = strings.Join(strings.Fields(page.Description), " ")
			facility.NotificationsHtml = page.NotificationsHTML
			facility.SpecialHoursHtml = page.SpecialHoursHTML
			for _, xerr := range page.Errors {
				facility.XErrors = append(facility.XErrors, loc.page(xerr))
			}
			for _, section := range page.Sections {
				group, xerrs := parseScheduleGroup(loc, page, facility.Name, section)
				facility.XErrors = append(facility.XErrors, xerrs...)
				facility.ScheduleGroups = append(facility.ScheduleGroups, group)
			}
			if err != nil {
				facility.XErrors = append(facility.XErrors, loc.page(fmt.Sprintf("failed to extract facility information: %v", err)))
			}
			data.Facilities = append(data.Facilities, facility.Build())
		}

		if listingPage.Next == nil {
			break
		}
		cur = listingPage.Next.String()
	}
	if facilities < 100 {
		return fmt.Errorf("less than 100 facilities returned, something might be wrong")
	}
	if *Scrape {
		data.Attribution = append(data.Attribution, "Compiled data © Patrick Gaskin. https://github.com/ottrec/scraper")
		data.Attribution = append(data.Attribution, "Facility information and schedules © City of Ottawa. "+listing)
		for _, attrib := range slices.Sorted(maps.Keys(geoAttrib)) {
			data.Attribution = append(data.Attribution, "Address data "+strings.TrimPrefix(attrib, "Data "))
		}
		if err := export(data.Build()); err != nil {
			return fmt.Errorf("export: %w", err)
		}
	}
	return nil
}

func export(pb *schema.Data) error {
	if name := *ExportProto; name != "" {
		slog.Info("exporting proto", "name", name)
		if err := os.WriteFile(name, []byte(schema.Proto()), 0644); err != nil {
			return fmt.Errorf("proto: write: %w", err)
		}
	}
	if name := *ExportPB; name != "" {
		slog.Info("exporting binpb", "name", name)
		if buf, err := (proto.MarshalOptions{
			Deterministic: true,
		}).Marshal(pb); err != nil {
			return fmt.Errorf("binpb: marshal: %w", err)
		} else if err := os.WriteFile(name, buf, 0644); err != nil {
			return fmt.Errorf("binpb: write: %w", err)
		}
	}
	if name, pretty := *ExportTextPB, *ExportPretty; name != "" {
		slog.Info("exporting textpb", "name", name, "pretty", pretty)
		opt := prototext.MarshalOptions{
			Multiline:    false,
			AllowPartial: false,
			EmitASCII:    !pretty,
		}
		buf, err := opt.Marshal(pb)
		if err != nil {
			return fmt.Errorf("textpb: marshal: %w", err)
		}
		if pretty {
			buf, err = textpbfmt.FormatWithConfig(buf, textpbfmt.Config{
				ExpandAllChildren:        true,
				SkipAllColons:            true,
				AllowTripleQuotedStrings: true,
				WrapStringsAtColumn:      120,
				WrapHTMLStrings:          true,
				WrapStringsAfterNewlines: true,
			})
			if err != nil {
				return fmt.Errorf("textpb: format: %w", err)
			}
		}
		if err := os.WriteFile(name, buf, 0644); err != nil {
			return fmt.Errorf("textpb: write: %w", err)
		}
	}
	if name, pretty := *ExportJSON, *ExportPretty; name != "" {
		slog.Info("exporting json", "name", name, "pretty", pretty)
		opt := protojson.MarshalOptions{
			EmitUnpopulated:   true,
			EmitDefaultValues: true,
			Multiline:         false,
			AllowPartial:      false,
			UseEnumNumbers:    true,
			UseProtoNames:     false,
		}
		buf, err := opt.Marshal(pb)
		if err != nil {
			return fmt.Errorf("json: marshal: %w", err)
		}
		if *ExportPretty {
			var buf1 bytes.Buffer
			if err := json.Indent(&buf1, buf, "", "  "); err != nil {
				return fmt.Errorf("json: format: %w", err)
			}
			buf = buf1.Bytes()
		}
		if err := os.WriteFile(name, buf, 0644); err != nil {
			return fmt.Errorf("json: write: %w", err)
		}
	}
	var cacheDate time.Time
	if ArchiveURL != "" {
		if ArchiveDate == "" {
			slog.Warn("no cache date, will not expand cachelinks")
		} else if sec, err := strconv.ParseInt(ArchiveDate, 10, 64); err != nil {
			slog.Warn("failed to parse cache date, will not expand cachelinks", "error", err)
		} else {
			cacheDate = time.Unix(sec, 0)
		}
	}
	if name := *ExportErrors; name != "" {
		slog.Info("exporting errors", "name", name)
		var names []string // cache file names, for cachelinks
		if !cacheDate.IsZero() && *Cache != "" {
			ds, _ := os.ReadDir(*Cache)
			for _, d := range ds {
				names = append(names, d.Name())
			}
		}
		var b bytes.Buffer
		for _, f := range pb.GetFacilities() {
			expand := expandCacheLink(cacheDate, names, f.GetSource().GetUrl())
			for i, err := range f.GetXErrors() {
				if i == 0 {
					b.WriteString("\n")
					b.WriteString(f.GetSource().GetUrl())
					b.WriteString("\n")
				}
				b.WriteString("- ")
				b.WriteString(expand(err))
				b.WriteString("\n")
			}
		}
		if err := os.WriteFile(name, b.Bytes(), 0644); err != nil {
			return fmt.Errorf("errors: write: %w", err)
		}
	}
	return nil
}

func expandCacheLink(cacheDate time.Time, names []string, pageURL string) func(msg string) string {
	var head string
	if u, err := url.Parse(pageURL); err == nil {
		if idx, ok := cachelink.KeyIndex(names, httpcache.Name(CacheCategoryFacility, u)); ok {
			head = cachelink.Head{Time: cacheDate, Page: idx}.String()
		}
	}
	return func(msg string) string {
		if rest, tail, ok := cachelink.CutSuffix(msg); ok && head != "" {
			return rest + " " + strings.TrimSuffix(ArchiveURL, "/") + "/" + head + tail
		}
		return msg
	}
}

func fetch(ctx context.Context, category, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(httpcache.CategoryContext(ctx, category), http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("response status %d", resp.StatusCode)
	}
	return resp, nil
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (fn roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

var _ http.RoundTripper = roundTripperFunc(nil)

func headerRoundTripper(next http.RoundTripper, domain, name, value string) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if matchDomain(domain, r.URL) {
			r2 := *r
			r2.Header = r.Header.Clone()
			if value == "" {
				r2.Header.Del(name)
			} else {
				r2.Header.Set(name, value)
			}
			r = &r2
		}
		return cmp.Or(next, http.DefaultTransport).RoundTrip(r)
	})
}

func rateLimitRoundTripper(next http.RoundTripper, domain string, limiter *rate.Limiter) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if matchDomain(domain, r.URL) {
			if err := limiter.Wait(r.Context()); err != nil {
				return nil, err
			}
		}
		return cmp.Or(next, http.DefaultTransport).RoundTrip(r)
	})
}

func matchDomain(domain string, u *url.URL) bool {
	if domain == "" {
		return true // match all
	}
	h := strings.Trim(strings.ToLower(u.Hostname()), ".")
	d := strings.ToLower(domain)
	if h == d {
		return true // exact match
	}
	if d[0] == '.' {
		return h == d[1:] || strings.HasSuffix(h, d)
	}
	return false
}
