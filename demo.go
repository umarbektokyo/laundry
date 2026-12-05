package main

import (
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// startDemoSite serves a tiny imitation of the laundry site on localhost, so
// the UI and booking flow can be tried without real credentials (DEMO=1).
// It returns the base URL.
func startDemoSite() string {
	var mu sync.Mutex
	booked := map[string]string{}  // machineID|date|hour -> resNr
	session := map[string]string{} // cookie -> machine type or pending ResNr
	next := 9000000

	mux := http.NewServeMux()
	sid := func(r *http.Request) string {
		if c, err := r.Cookie("PHPSESSID"); err == nil {
			return c.Value
		}
		return ""
	}
	mux.HandleFunc("/login/submit.php", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: fmt.Sprint(time.Now().UnixNano()), Path: "/"})
		w.Write([]byte(`<script> document.location = '../StartSite.php?ID=1&UserID=demo'; </script>`))
	})
	mux.HandleFunc("/StartSite.php", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/findmachinetypes.php", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/main.php", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<div id="BtnLogout"></div><span class='BalanceAmount'>&#8364; <span id='LblUserCredits'>3,00</span></span>`))
	})
	mux.HandleFunc("/GenUserQrcode.php", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<div id="QR_container" data-qrtext="DEMO-ACCESS-CODE-1234"></div><script>$('#QR_container').qrcode({"text": "DEMO-ACCESS-CODE-1234"});</script>`))
	})
	mux.HandleFunc("/BookingOverview.php", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var b strings.Builder
		b.WriteString(`<div id="BookingTable"><table><tr><th>Date</th></tr>`)
		for k, res := range booked {
			p := strings.Split(k, "|")
			d, _ := time.Parse("2006-01-02", p[1])
			name := "Washing Mach."
			if p[0] == "46" {
				name = "Dryer"
			}
			fmt.Fprintf(&b, `<tr><!-- <td onclick='RemoveBooking(%s)'></td> --><td><p class=''>%s</p></td><td><p class=''>%s:00->%s:59</p></td><td><p class=''>DEMO</p></td><td><p class='BookingReady'>%s</p></td></tr>`,
				res, d.Format("02-01"), p[2], p[2], name)
		}
		b.WriteString(`</table></div>`)
		w.Write([]byte(b.String()))
	})
	mux.HandleFunc("/FindAvailableFromMachineType.php", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		mt := q.Get("ObjectMachineTypeID")
		if mt == "" {
			mt = session[sid(r)]
		}
		session[sid(r)] = mt
		d := day(time.Now().In(siteLoc()))
		if s := q.Get("Start_Date"); s != "" {
			d, _ = time.ParseInLocation("02-01-2006", s, siteLoc())
		}
		if d.Sub(day(time.Now().In(siteLoc()))) > 2*24*time.Hour+time.Hour {
			w.Write([]byte("In advance you can book a maximum of 2 days!"))
			return
		}
		price := "2.00"
		if mt == "46" {
			price = "1.00"
		}
		var b strings.Builder
		for h := 0; h < 24; h++ {
			key := fmt.Sprintf("%s|%s|%02d", mt, d.Format("2006-01-02"), h)
			hs := fnv.New32a()
			hs.Write([]byte(key))
			free := int(hs.Sum32() % 3) // pseudo-random but stable: 0, 1 or 2 free
			if h >= 9 && h <= 13 && d.Weekday()%6 == 0 {
				free = 0 // weekend mornings are always gone, like the real thing
			}
			if res, ok := booked[key]; ok {
				fmt.Fprintf(&b, `<div class='BookedByYou' name='%s'><span class='TijdsBlokTijd'>%02d:00 - %02d:59</span></div>`, res, h, h)
			} else if free > 0 {
				fmt.Fprintf(&b, `<div topay='0' name='24|%s|%02d:00:00|%02d:59' class='DivCalendarObjectTijdsBlokNotBooked'><span class='TijdsBlokTijd'>%02d:00 - %02d:59</span><span class='TijdsBlokVrij'>Available for booking:%d </span><span>Pay on delivery : &euro; %s</span></div>`,
					d.Format("2006-01-02"), h, h, h, h, free, price)
			} else {
				fmt.Fprintf(&b, `<div class='BookedNotByYou' rel='ObjID24'><span class='TijdsBlokTijd'>%02d:00 - %02d:59</span></div>`, h, h)
			}
		}
		w.Write([]byte(b.String()))
	})
	mux.HandleFunc("/AnnouncmentBooking.php", func(w http.ResponseWriter, r *http.Request) {
		if res := r.URL.Query().Get("ResNr"); res != "" {
			mu.Lock()
			session[sid(r)+"res"] = res
			mu.Unlock()
		}
	})
	mux.HandleFunc("/ConfirmCreateBooking.php", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<script> $( "#phpload" ).load( "CreateBooking.php?value=" + Value ); </script>`))
	})
	mux.HandleFunc("/CreateBooking.php", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.Split(r.URL.Query().Get("value"), "|")
		if len(p) == 4 {
			next++
			booked[session[sid(r)]+"|"+p[1]+"|"+p[2][:2]] = fmt.Sprint(next)
		}
	})
	mux.HandleFunc("/DeleteBooking.php", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		res := session[sid(r)+"res"]
		for k, v := range booked {
			if v == res {
				delete(booked, k)
			}
		}
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	go http.Serve(ln, mux)
	return "http://" + ln.Addr().String()
}
