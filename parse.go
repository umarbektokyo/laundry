package main

import (
	"errors"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The site renders plain, machine-generated HTML, so a few regexes are enough
// (and keep us at zero dependencies).

var ErrNotOpen = errors.New("date not open for booking yet")

type SlotState string

const (
	SlotFree  SlotState = "free"
	SlotTaken SlotState = "taken"
	SlotMine  SlotState = "mine"
)

type Slot struct {
	Hour      int       `json:"hour"`
	Start     string    `json:"start"` // "10:00"
	End       string    `json:"end"`   // "10:59"
	State     SlotState `json:"state"`
	Available int       `json:"available"`       // machines free in this hour
	Value     string    `json:"value,omitempty"` // booking key, e.g. 24|2026-12-07|10:00:00|10:59
	ResNr     string    `json:"resNr,omitempty"` // reservation id when State == mine
	Price     string    `json:"price,omitempty"` // "2.00", paid on delivery
}

type Booking struct {
	ID      string `json:"id"`
	Date    string `json:"date"` // YYYY-MM-DD
	Start   string `json:"start"`
	End     string `json:"end"`
	Place   string `json:"place"`
	Machine string `json:"machine"`
	Status  string `json:"status"` // BookingReady / BookingBusy / BookingFinished
}

var (
	reBlock      = regexp.MustCompile(`(?s)<div ([^>]*)>\s*<span class=['"]TijdsBlokTijd['"]>(\d{2}):(\d{2}) - (\d{2}):(\d{2})</span>(.*?)</div>`)
	reAttr       = regexp.MustCompile(`([\w-]+)=['"]([^'"]*)['"]`)
	reFreeN      = regexp.MustCompile(`Available for booking:\s*(\d+)`)
	rePrice      = regexp.MustCompile(`(?:&euro;|€)\s*([\d.,]+)`)
	reNotOpen    = regexp.MustCompile(`(?i)in advance you can book a maximum of`)
	reComment    = regexp.MustCompile(`(?s)<!--.*?-->`)
	reScript     = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reRemove     = regexp.MustCompile(`RemoveBooking\((\d+)\)`)
	reP          = regexp.MustCompile(`<p class=['"]([^'"]*)['"]>([^<]*)</p>`)
	reJSRedirect = regexp.MustCompile(`(?:document|window)\.location(?:\.href)?\s*=\s*['"]([^'"]+)['"]`)
	reBalance    = regexp.MustCompile(`id=['"]LblUserCredits['"][^>]*>\s*(-?[\d.]*,?\d+)\s*<`)
	reQRAttr     = regexp.MustCompile(`data-qrtext="([^"]*)"`)
	reQRText     = regexp.MustCompile(`"text"\s*:\s*"([^"\\]*)"`)
	reLoginErr   = regexp.MustCompile(`(?s)id=['"]ErrorBox['"][^>]*>\s*<p>([^<]+)</p>`)
)

func attrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range reAttr.FindAllStringSubmatch(s, -1) {
		m[a[1]] = a[2]
	}
	return m
}

// parseSlots reads FindAvailableFromMachineType.php output.
func parseSlots(html string) ([]Slot, error) {
	if reNotOpen.MatchString(html) {
		return nil, ErrNotOpen
	}
	var out []Slot
	for _, m := range reBlock.FindAllStringSubmatch(html, -1) {
		a := attrs(m[1])
		h, _ := strconv.Atoi(m[2])
		s := Slot{Hour: h, Start: m[2] + ":" + m[3], End: m[4] + ":" + m[5]}
		class := a["class"]
		switch {
		case strings.Contains(class, "NotBooked"):
			s.State = SlotFree
			s.Value = a["name"]
			if n := reFreeN.FindStringSubmatch(m[6]); n != nil {
				s.Available, _ = strconv.Atoi(n[1])
			}
			if p := rePrice.FindStringSubmatch(m[6]); p != nil {
				s.Price = p[1]
			}
		case strings.Contains(class, "BookedByYou"):
			s.State = SlotMine
			s.ResNr = a["name"]
		default:
			s.State = SlotTaken
		}
		out = append(out, s)
	}
	return out, nil
}

// parseBookings reads the "Your bookings" table from main.php.
func parseBookings(html string, now time.Time) []Booking {
	i := strings.Index(html, "BookingTable")
	if i < 0 {
		return nil
	}
	html = html[i:]
	if j := strings.Index(html, "</table>"); j > 0 {
		html = html[:j]
	}
	var out []Booking
	for _, row := range strings.Split(html, "<tr")[1:] {
		id := reRemove.FindStringSubmatch(row)
		if id == nil {
			continue
		}
		ps := reP.FindAllStringSubmatch(reComment.ReplaceAllString(row, ""), -1)
		if len(ps) < 4 {
			continue
		}
		t := strings.NewReplacer("&gt;", ">", " ", "").Replace(ps[1][2])
		start, end, _ := strings.Cut(t, "->")
		out = append(out, Booking{
			ID:      id[1],
			Date:    inferDate(ps[0][2], now),
			Start:   start,
			End:     end,
			Place:   strings.TrimSpace(ps[2][2]),
			Machine: strings.TrimSpace(ps[3][2]),
			Status:  ps[3][1],
		})
	}
	return out
}

// inferDate turns "dd-mm" into YYYY-MM-DD, picking the year closest to now.
func inferDate(ddmm string, now time.Time) string {
	t, err := time.ParseInLocation("02-01-2006", ddmm+"-"+strconv.Itoa(now.Year()), now.Location())
	if err != nil {
		return ddmm
	}
	if t.Sub(now) > 180*24*time.Hour {
		t = t.AddDate(-1, 0, 0)
	} else if now.Sub(t) > 180*24*time.Hour {
		t = t.AddDate(1, 0, 0)
	}
	return t.Format("2006-01-02")
}

var reBounce = regexp.MustCompile(`(?:window|top)\.location\.href\s*=\s*['"]\\?/?index\.html['"]`)

// isLoginPage reports whether the site wants us to log in again: either the
// login form itself, or the JS redirect it sends when the session expired.
// parseBalance reads the credit balance from main.php ("13,00") and returns
// it in cents. ok is false when the balance isn't on the page.
func parseBalance(html string) (cents int, ok bool) {
	m := reBalance.FindStringSubmatch(html)
	if m == nil {
		return 0, false
	}
	euros, frac, _ := strings.Cut(strings.ReplaceAll(m[1], ".", ""), ",")
	e, err := strconv.Atoi(euros)
	if err != nil {
		return 0, false
	}
	f, _ := strconv.Atoi((frac + "00")[:2])
	if strings.HasPrefix(euros, "-") {
		f = -f
	}
	return e*100 + f, true
}

func isLoginPage(html string) bool {
	return strings.Contains(html, `id="FormLogin"`) || strings.Contains(html, `name="PwdInput"`) ||
		(reBounce.MatchString(html) && !strings.Contains(html, "BtnLogout") && !strings.Contains(html, "TijdsBlok"))
}

func loginError(html string) string {
	if m := reLoginErr.FindStringSubmatch(html); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// parseAccessCode finds the text the site turns into the machine access QR
// code (GenUserQrcode.php). It sits in a data attribute and in the script that
// draws the code; both hold the same value.
func parseAccessCode(page string) string {
	if m := reQRAttr.FindStringSubmatch(page); m != nil {
		if t := html.UnescapeString(m[1]); t != "" {
			return t
		}
	}
	if m := reQRText.FindStringSubmatch(page); m != nil {
		return m[1]
	}
	return ""
}
