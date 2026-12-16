package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

func fetchPage(ctx context.Context, category, u string) (*goquery.Document, time.Time, error) {
	slog.Info("fetch page", "url", u, "category", category)

	resp, err := fetch(ctx, category, u)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer resp.Body.Close()

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return nil, time.Time{}, err
	}
	doc.Url = resp.Request.URL

	if doc.Find(`#main-content, #ottux-header, meta[name='dcterms.title'], meta[content*='drupal']`).Length() == 0 {
		if h, _ := doc.Html(); strings.Contains(h, "Pardon Our Interruption") || strings.Contains(h, "showBlockPage()") || strings.Contains(h, "Request unsuccessful. Incapsula incident ID: ") {
			return nil, time.Time{}, fmt.Errorf("imperva blocked request")
		}
		return nil, time.Time{}, fmt.Errorf("page content not found, might be imperva")
	}

	date, _ := time.Parse(http.TimeFormat, resp.Header.Get("Date"))
	return doc, date, nil
}

// resolve resolves a href from against the document.
func resolve(d *goquery.Document, href string) (*url.URL, error) {
	base, _ := d.Find("base").Attr("href")
	return resolveHref(d.Url, base, href)
}

// resolveHref resolves a href against a page URL and its base href, if any.
func resolveHref(u *url.URL, base, href string) (*url.URL, error) {
	var err error
	if base != "" {
		if u, err = u.Parse(base); err != nil {
			return nil, fmt.Errorf("parse base href %q: %w", base, err)
		}
	}
	if href != "" {
		if u, err = u.Parse(href); err != nil {
			return nil, fmt.Errorf("parse href %q: %w", href, err)
		}
	}
	return u, nil
}

func findOne(s *goquery.Selection, sel, what string) (*goquery.Selection, error) {
	if s == nil {
		return nil, fmt.Errorf("%s (%#q) not found", what, sel)
	}

	s = s.Find(sel)
	if n := s.Length(); n == 0 {
		return nil, fmt.Errorf("%s (%#q) not found", what, sel)
	} else if n > 1 {
		return nil, fmt.Errorf("multiple (%d) %s (%#q) found", n, what, sel)
	}
	return s, nil
}

// scrapeMainContentBlock extracts the main content block from a City of Ottawa
// page.
func scrapeMainContentBlock(doc *goquery.Document) (*goquery.Selection, error) {
	return findOne(doc.Selection, `#block-mainpagecontent`, "main page content wrapper")
}

// scrapePagerNext extracts the next paginated URL from a section of a City of
// Ottawa page, returning nil if there is no next page.
func scrapePagerNext(doc *goquery.Document, s *goquery.Selection) (*url.URL, error) {
	pager, err := findOne(s, `nav.pagerer-pager-basic[role="navigation"]`, "accessiblepager widget")
	if err != nil {
		return nil, err
	}

	next := pager.Find(`a[rel="next"]`)
	if n := next.Length(); n == 0 {
		if pager.Find(`a[rel="prev"]`).Length() == 0 {
			return nil, fmt.Errorf("no next or prev link found in pager")
		}
		return nil, nil
	} else if n > 1 {
		return nil, fmt.Errorf("multiple next links found (wtf)")
	}

	href := next.AttrOr("href", "")
	if href == "" {
		return nil, fmt.Errorf("href is empty")
	}
	return resolve(doc, href)
}

// listingPage contains the extracted raw content of a place listing page.
type listingPage struct {
	Next  *url.URL // nil on the last page
	Items []listingPageItem
}

// listingPageItem is a row of the place listing.
type listingPageItem struct {
	URL     *url.URL
	Name    string
	Address string
}

// extractListingPage extracts the rows and the next page of the place listing.
func extractListingPage(doc *goquery.Document) (page listingPage, err error) {
	content, err := scrapeMainContentBlock(doc)
	if err != nil {
		return page, err
	}

	if page.Next, err = scrapePagerNext(doc, content); err != nil {
		return page, err
	}

	view, err := findOne(content, `.view-place-listing-search`, "place listing view")
	if err != nil {
		return page, err
	}

	table, err := findOne(view, `table`, "place listing result table")
	if err != nil {
		return page, err
	}

	rows := table.Find(`tbody > tr`)
	if rows.Length() == 0 {
		return page, fmt.Errorf("no rows found")
	}

	for i, row := range rows.EachIter() {
		if x := func() error {
			rowTitle, err := findOne(row, `td[headers="view-title-table-column"]`, "title column")
			if err != nil {
				return err
			}

			rowURL, err := findOne(rowTitle, `a[href]`, "row link")
			if err != nil {
				return err
			}

			rowAddress, err := findOne(row, `td[headers="view-field-address-table-column"]`, "address column")
			if err != nil {
				return err
			}

			href := rowURL.AttrOr("href", "")
			if href == "" {
				return fmt.Errorf("href is empty")
			}

			u, err := resolve(doc, href)
			if err != nil {
				return err
			}

			page.Items = append(page.Items, listingPageItem{
				URL:     u,
				Name:    rowTitle.Text(),
				Address: rowAddress.Text(),
			})
			return nil
		}(); x != nil {
			return page, fmt.Errorf("row %d: %w", i+1, x)
		}
	}
	return page, nil
}

// scrapeCollapseSections iterates over collapse section widgets contained
// within s. The index is 1-based.
func scrapeCollapseSections(s *goquery.Selection, fn func(index int, title string, content *goquery.Selection) error) error {
	buttons := s.Find(`[role="button"][data-toggle="collapse"][data-target]`)
	if buttons.Length() == 0 && s.Find(`div.collapse-region`).Length() != 0 {
		return fmt.Errorf("no collapse sections found, but collapse-region found")
	}
	for i, btn := range buttons.EachIter() {
		title := strings.TrimSpace(btn.Text())
		if x := func() error {
			tgt, _ := btn.Attr("data-target")

			content, err := findOne(s, tgt, "collapse section content")
			if err != nil {
				return err
			}

			if err := fn(i+1, title, content); err != nil {
				return fmt.Errorf("process %q: %w", title, err)
			}
			return nil
		}(); x != nil {
			return fmt.Errorf("section %d (%q): %w", i+1, title, x)
		}
	}
	return nil
}

// scrapeNodeField gets a node field, ensuring it is the expected type.
func scrapeNodeField(s *goquery.Selection, name, typ string, array, optional bool) (*goquery.Selection, error) {
	fields := s.Find(".field")
	if fields.Length() == 0 {
		return nil, fmt.Errorf("no fields found")
	}

	fields = fields.Filter(".field--name-field-" + name)
	if fields.Length() == 0 {
		if optional {
			return fields, nil
		}
		return nil, fmt.Errorf("field %q not found", name)
	}

	if fields.Length() > 1 {
		return nil, fmt.Errorf("multiple (%d) fields with name %q found, expected one", fields.Length(), name)
	}
	field := fields.First()

	if !field.HasClass("field--type-" + typ) {
		return nil, fmt.Errorf("field %q does not have type %q", name, typ)
	}

	var (
		items   *goquery.Selection
		isArray bool
	)
	switch {
	case field.HasClass("field__items"):
		items = field.Find(".field__item")
		isArray = true
	case field.HasClass("field__item"):
		items = field
	default:
		if tmp := field.Find(".field__items"); tmp.Length() != 0 {
			items = tmp.Find(".field__item")
			isArray = true
		} else {
			items = field.Find(".field__item")
		}
	}
	if !isArray && items.Length() > 1 {
		return nil, fmt.Errorf("field %q is not an array, but found multiple field__item elements (wtf)", name)
	}
	if items.Length() == 0 {
		return nil, fmt.Errorf("field %q does not contain field__item value (wtf)", name)
	}
	if array != isArray {
		if array {
			return nil, fmt.Errorf("field %q is not an array, expected one", name)
		} else {
			return nil, fmt.Errorf("field %q is an array, expected not", name)
		}
	}
	return items, nil
}

// facilityPage contains the extracted raw content of a facility page.
type facilityPage struct {
	URL               *url.URL
	BaseHref          string // href of the base element, if any
	Description       string
	NotificationsHTML string
	SpecialHoursHTML  string
	Sections          []facilityPageSection
	Errors            []string
}

// facilityPageSection is the content of a collapse section which appears to be
// a schedule group.
type facilityPageSection struct {
	Index       int // 1-based, including all collapse sections
	Label       string
	ChangesHTML string               // contents of the "schedule changes" blocks
	Buttons     []facilityPageButton // all buttons
	Lead        []string             // paragraphs before the first table
	Tables      []facilityPageScheduleTable
	Errors      []string
}

type facilityPageButton struct {
	Label string // without icons and accessibility text
	Href  string
}

// facilityPageScheduleTable is the text of a table, with [splitTimesSeqLineSep]
// at block element boundaries (see [nodeText]).
type facilityPageScheduleTable struct {
	Caption string     // caption element, if any
	Before  string     // paragraph directly before the table, if any (fallback for caption, first seen 2026-08-21)
	Rows    [][]string // [row][cell]content
}

// extractFacilityPage extracts the content of a facility page. If err is
// non-nil, a partial page is still returned.
func extractFacilityPage(doc *goquery.Document) (page facilityPage, err error) {
	page.URL = doc.Url
	page.BaseHref, _ = doc.Find("base").Attr("href")

	content, err := scrapeMainContentBlock(doc)
	if err != nil {
		return page, err
	}

	node, err := findOne(content, `.node.node--type-place`, "place node")
	if err != nil {
		return page, err
	}

	if field, err := scrapeNodeField(node, "description", "text-long", false, true); err != nil {
		page.Errors = append(page.Errors, fmt.Sprintf("extract facility description: %v", err))
	} else {
		page.Description = field.Text()
	}

	if field, err := scrapeNodeField(node, "notification-details", "text-long", false, true); err != nil {
		page.Errors = append(page.Errors, fmt.Sprintf("extract facility notifications: %v", err))
	} else if raw, err := field.Html(); err != nil {
		page.Errors = append(page.Errors, fmt.Sprintf("extract facility notifications: %v", err))
	} else {
		page.NotificationsHTML = raw
	}

	if field, err := scrapeNodeField(node, "hours-details", "text-long", false, true); err != nil {
		page.Errors = append(page.Errors, fmt.Sprintf("extract facility notifications: %v", err))
	} else if raw, err := field.Html(); err != nil {
		page.Errors = append(page.Errors, fmt.Sprintf("extract facility notifications: %v", err))
	} else {
		page.SpecialHoursHTML = raw
	}

	err = scrapeCollapseSections(node, func(index int, label string, content *goquery.Selection) error {
		// we need to determine this here (rather than during parsing) since
		// other sections look completely different
		if !strings.Contains(label, "drop-in") && !strings.Contains(label, "schedule") && content.Find(`a[href*="reservation.frontdesksuite"],p:contains("schedules listed in the charts below"),th:contains("Monday")`).Length() == 0 {
			return nil // probably not a schedule group
		}
		section := facilityPageSection{Index: index, Label: label}

		var changes []string
		for _, scheduleChangeH := range content.Find("h1,h2,h3,h4,h5,h6").FilterFunction(func(i int, s *goquery.Selection) bool {
			return strings.HasPrefix(strings.TrimSpace(strings.ToLower(s.Text())), "schedule change")
		}).EachIter() {
			if sel := scheduleChangeH.Parent(); sel.Is(".text-formatted.field.field--name-field-body.field--type-text-long.field--label-hidden.field__item") && sel.Children().First().IsSelection(scheduleChangeH) {
				scheduleChangeH.Remove()
				if raw, err := sel.Html(); err == nil {
					changes = append(changes, strings.TrimSpace(raw))
				} else {
					section.Errors = append(section.Errors, fmt.Sprintf("parse schedule changes for schedule group %q: %v", label, err))
				}
			} else {
				slog.Warn("schedule changes is not a field, falling back to extracting the next ul element")
				if sel := scheduleChangeH.Next(); sel.Is("ul") {
					if raw, err := sel.Html(); err == nil {
						changes = append(changes, "<ul>"+raw+"</ul>")
					} else {
						section.Errors = append(section.Errors, fmt.Sprintf("parse schedule changes for schedule group %q: %v", label, err))
					}
				} else {
					section.Errors = append(section.Errors, fmt.Sprintf("parse schedule changes for schedule group %q: header is not followed by a list", label))
				}
			}
		}
		section.ChangesHTML = strings.Join(changes, "\n")

		for _, btn := range content.Find(".btn").EachIter() {
			tmp := btn.Clone()
			tmp.Find(".fas").Remove()             // font-awesome icons
			tmp.Find(".visually-hidden").Remove() // accessibility text
			section.Buttons = append(section.Buttons, facilityPageButton{
				Label: tmp.Text(),
				Href:  btn.AttrOr("href", ""),
			})
		}

		for _, el := range content.Find("p,table").EachIter() {
			if el.Is("table") {
				break
			}
			section.Lead = append(section.Lead, el.Text())
		}

		for _, table := range content.Find("table").EachIter() {
			section.Tables = append(section.Tables, extractScheduleTable(table))
		}

		page.Sections = append(page.Sections, section)
		return nil
	})
	return page, err
}

// extractScheduleTable extracts the text of a schedule table.
func extractScheduleTable(el *goquery.Selection) (table facilityPageScheduleTable) {
	table.Caption = nodeText(el.Find("caption").First(), splitTimesSeqLineSep)
	if prev := el.Prev(); prev.Is("p") {
		table.Before = nodeText(prev, splitTimesSeqLineSep)
	}
	for _, row := range el.Find("tr").EachIter() {
		var cells []string
		for _, cell := range row.Find("th,td").EachIter() {
			cells = append(cells, nodeText(cell, splitTimesSeqLineSep))
		}
		table.Rows = append(table.Rows, cells)
	}
	return table
}

var blockElements = map[string]bool{
	"br": true, "p": true, "div": true, "li": true, "ul": true, "ol": true,
	"tr": true, "table": true, "blockquote": true, "hr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

// nodeText is like [goquery.Selection.Text], but inserts sep at block elements
// boundaries. It doesn't elide whitespace. This neutralizes quite a few city
// typos and spacing inconsistencies (e.g., "Saturday<br>*Play Free", "Cardio
// and strength -<br>older adult", or "2:30 - 3:30 pm<br>7 - 8 pm").
func nodeText(sel *goquery.Selection, sep rune) string {
	var b strings.Builder
	var fn func(*html.Node)
	fn = func(n *html.Node) {
		for c := range n.ChildNodes() {
			switch c.Type {
			case html.TextNode:
				b.WriteString(c.Data)
			case html.ElementNode:
				if blockElements[c.Data] {
					b.WriteRune(sep)
					fn(c)
					b.WriteRune(sep)
				} else {
					fn(c)
				}
			default:
				fn(c)
			}
		}
	}
	for _, n := range sel.Nodes {
		fn(n)
	}
	return b.String()
}
