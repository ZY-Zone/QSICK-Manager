package launcher

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// 概览页的天气 / 位置 / 网络卡片。
//
// 启动器不主动打扰用户：只在后台每 10 分钟取一次 IP 归属地与天气，结果缓存在内存里，
// Info() 只读快照，不会因为外部接口慢而卡住界面。取不到就显示"无法获取"，不弹错。

const (
	netRefreshInterval = 10 * time.Minute
	ipAPIURL           = "http://ip-api.com/json/?fields=status,message,query,city,regionName,country,lat,lon,timezone,isp&lang=zh-CN"
	fallbackGeoURL     = "https://ipapi.co/json/"
	weatherAPIURL      = "https://api.open-meteo.com/v1/forecast"
)

// NetSnapshot 是给界面的网络快照。
type NetSnapshot struct {
	Ready     bool   `json:"ready"`
	Err       string `json:"err"`
	UpdatedAt int64  `json:"updated_at"`
	IP        string `json:"ip"`
	City      string `json:"city"`
	Region    string `json:"region"`
	Country   string `json:"country"`
	ISP       string `json:"isp"`
	Timezone  string `json:"timezone"`
	Lat       float64 `json:"lat"`
	Lon       float64 `json:"lon"`

	WeatherText string  `json:"weather_text"`
	Code        int     `json:"code"`
	Temp        float64 `json:"temp"`
	Feels       float64 `json:"feels"`
	High        float64 `json:"high"`
	Low         float64 `json:"low"`
	Humidity    float64 `json:"humidity"`
	Wind        float64 `json:"wind"`
	HasWeather  bool    `json:"has_weather"`

	Online    bool  `json:"online"`
	LatencyMS int64 `json:"latency_ms"`
}

type netState struct {
	mu   sync.Mutex
	snap NetSnapshot
}

// StartNetProbe 启动后台探测（只启动一次）。
func (l *Launcher) StartNetProbe() {
	go func() {
		l.refreshNet()
		ticker := time.NewTicker(netRefreshInterval)
		defer ticker.Stop()
		for range ticker.C {
			l.refreshNet()
		}
	}()
}

func (l *Launcher) netSnapshot() NetSnapshot {
	l.net.mu.Lock()
	defer l.net.mu.Unlock()
	return l.net.snap
}

func (l *Launcher) setNet(fn func(*NetSnapshot)) {
	l.net.mu.Lock()
	defer l.net.mu.Unlock()
	fn(&l.net.snap)
}

// refreshNet 取 IP 归属地，再按坐标取天气。
func (l *Launcher) refreshNet() {
	client := &http.Client{Timeout: 10 * time.Second}
	started := time.Now()

	snap := NetSnapshot{Ready: true}
	if err := fetchGeo(client, &snap); err != nil {
		// 第一源失败时换一个接口；都失败就只标网络异常，保留旧数据由调用方决定。
		if fallbackErr := fetchGeoFallback(client, &snap); fallbackErr != nil {
			snap.Err = err.Error()
			snap.Online = false
			snap.UpdatedAt = time.Now().Unix()
			l.setNet(func(current *NetSnapshot) {
				// 有旧数据时保留 IP/坐标，只更新在线状态。
				if current.IP != "" {
					current.Online = false
					current.Err = snap.Err
					current.UpdatedAt = snap.UpdatedAt
					return
				}
				*current = snap
			})
			return
		}
	}

	snap.LatencyMS = time.Since(started).Milliseconds()
	snap.Online = true
	snap.UpdatedAt = time.Now().Unix()

	if snap.Lat != 0 || snap.Lon != 0 {
		if err := fetchWeather(client, &snap); err == nil {
			snap.HasWeather = true
		}
	}
	l.setNet(func(current *NetSnapshot) { *current = snap })
}

type geoResult struct {
	Status     string  `json:"status"`
	Message    string  `json:"message"`
	Query      string  `json:"query"`
	City       string  `json:"city"`
	RegionName string  `json:"regionName"`
	Country    string  `json:"country"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Timezone   string  `json:"timezone"`
	ISP        string  `json:"isp"`
}

func fetchGeo(client *http.Client, snap *NetSnapshot) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ipAPIURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result geoResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if result.Status != "success" {
		if result.Message != "" {
			return &netError{msg: result.Message}
		}
		return &netError{msg: "IP 归属地查询失败"}
	}
	applyGeo(snap, result.Query, result.City, result.RegionName, result.Country, result.Timezone, result.ISP, result.Lat, result.Lon)
	return nil
}

// fetchGeoFallback 用 ipapi.co 兜底（字段名和 ip-api 不同）。
func fetchGeoFallback(client *http.Client, snap *NetSnapshot) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fallbackGeoURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct {
		IP       string  `json:"ip"`
		City     string  `json:"city"`
		Region   string  `json:"region"`
		Country  string  `json:"country_name"`
		Timezone string  `json:"timezone"`
		Org      string  `json:"org"`
		Lat      float64 `json:"latitude"`
		Lon      float64 `json:"longitude"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if result.IP == "" {
		return &netError{msg: "IP 归属地查询失败"}
	}
	applyGeo(snap, result.IP, result.City, result.Region, result.Country, result.Timezone, result.Org, result.Lat, result.Lon)
	return nil
}

func applyGeo(snap *NetSnapshot, ip, city, region, country, timezone, isp string, lat, lon float64) {
	snap.IP = ip
	snap.City = city
	snap.Region = region
	snap.Country = country
	snap.Timezone = timezone
	snap.ISP = isp
	snap.Lat = lat
	snap.Lon = lon
}

func fetchWeather(client *http.Client, snap *NetSnapshot) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	url := weatherAPIURL +
		"?latitude=" + ftoa(snap.Lat) + "&longitude=" + ftoa(snap.Lon) +
		"&current=temperature_2m,apparent_temperature,relative_humidity_2m,wind_speed_10m,weather_code" +
		"&daily=temperature_2m_max,temperature_2m_min&timezone=auto&forecast_days=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct {
		Current struct {
			Temp      float64 `json:"temperature_2m"`
			Feels     float64 `json:"apparent_temperature"`
			Humidity  float64 `json:"relative_humidity_2m"`
			Wind      float64 `json:"wind_speed_10m"`
			Code      int     `json:"weather_code"`
		} `json:"current"`
		Daily struct {
			High []float64 `json:"temperature_2m_max"`
			Low  []float64 `json:"temperature_2m_min"`
		} `json:"daily"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	snap.Temp = result.Current.Temp
	snap.Feels = result.Current.Feels
	snap.Humidity = result.Current.Humidity
	snap.Wind = result.Current.Wind
	snap.Code = result.Current.Code
	snap.WeatherText = weatherText(result.Current.Code)
	if len(result.Daily.High) > 0 {
		snap.High = result.Daily.High[0]
	}
	if len(result.Daily.Low) > 0 {
		snap.Low = result.Daily.Low[0]
	}
	return nil
}

// weatherText 把 WMO 天气代码翻成中文。
func weatherText(code int) string {
	switch code {
	case 0:
		return "晴"
	case 1:
		return "大部晴朗"
	case 2:
		return "多云"
	case 3:
		return "阴"
	case 45, 48:
		return "雾"
	case 51, 53, 55:
		return "毛毛雨"
	case 56, 57:
		return "冻毛毛雨"
	case 61:
		return "小雨"
	case 63:
		return "中雨"
	case 65:
		return "大雨"
	case 66, 67:
		return "冻雨"
	case 71:
		return "小雪"
	case 73:
		return "中雪"
	case 75:
		return "大雪"
	case 77:
		return "米雪"
	case 80, 81:
		return "阵雨"
	case 82:
		return "强阵雨"
	case 85, 86:
		return "阵雪"
	case 95:
		return "雷阵雨"
	case 96, 99:
		return "雷阵雨伴冰雹"
	default:
		return "未知"
	}
}

type netError struct{ msg string }

func (e *netError) Error() string { return e.msg }

// ftoa 把坐标格式化成接口要的十进制字符串。
func ftoa(value float64) string {
	return strconv.FormatFloat(value, 'f', 4, 64)
}
