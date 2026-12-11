package core

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 图片会话使用 Asia/Shanghai，未带时区的上游恢复提示按同一时区解释。
var rateLimitZone = time.FixedZone("Asia/Shanghai", 8*60*60)
var rateLimitCalendarPattern = regexp.MustCompile(`(?:([0-9]{4})年[[:space:]]*)?([0-9]{1,2})月[[:space:]]*([0-9]{1,2})日(?:[[:space:]]*([0-9]{1,2})[:：]([0-9]{2}))?`)
var rateLimitDayClockPattern = regexp.MustCompile(`(?i)(后天|明天|今天|day after tomorrow|tomorrow|today)[[:space:]]*(?:的|at)?[[:space:]]*([0-9]{1,2})[:：]([0-9]{2})`)
var rateLimitClockPattern = regexp.MustCompile(`([0-9]{1,2})[:：]([0-9]{2})[[:space:]]*(?:后|之后|起)`)

// date 表示只给出了恢复日期，不把本地试探时间展示成上游承诺的准确时刻。
func rateLimitMessageTime(message string, now time.Time) (time.Time, string, bool) {
	local := now.In(rateLimitZone)
	if m := rateLimitCalendarPattern.FindStringSubmatch(message); len(m) > 0 {
		year := local.Year()
		explicitYear := m[1] != ""
		if explicitYear {
			year, _ = strconv.Atoi(m[1])
		}
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		hour, minute := 0, 0
		if m[4] != "" {
			hour, _ = strconv.Atoi(m[4])
			minute, _ = strconv.Atoi(m[5])
		}
		if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 {
			return time.Time{}, "", false
		}
		target := time.Date(year, time.Month(month), day, hour, minute, 0, 0, rateLimitZone)
		if target.Month() != time.Month(month) || target.Day() != day {
			return time.Time{}, "", false
		}
		// 缺少年份的月份日期只在日期已经过去时跨年；当天且时刻已过不猜下一年。
		if !explicitYear && (month < int(local.Month()) || month == int(local.Month()) && day < local.Day()) {
			target = time.Date(year+1, time.Month(month), day, hour, minute, 0, 0, rateLimitZone)
			if target.Month() != time.Month(month) || target.Day() != day {
				return time.Time{}, "", false
			}
		}
		source := "message-time"
		if m[4] == "" {
			source = "message-date"
		}
		return target, source, target.After(now)
	}
	if m := rateLimitDayClockPattern.FindStringSubmatch(message); len(m) > 0 {
		hour, _ := strconv.Atoi(m[2])
		minute, _ := strconv.Atoi(m[3])
		if hour > 23 || minute > 59 {
			return time.Time{}, "", false
		}
		days := 0
		switch strings.ToLower(m[1]) {
		case "明天", "tomorrow":
			days = 1
		case "后天", "day after tomorrow":
			days = 2
		}
		target := time.Date(local.Year(), local.Month(), local.Day()+days, hour, minute, 0, 0, rateLimitZone)
		return target, "message-time", target.After(now)
	}
	if m := rateLimitClockPattern.FindStringSubmatch(message); len(m) > 0 {
		hour, _ := strconv.Atoi(m[1])
		minute, _ := strconv.Atoi(m[2])
		if hour > 23 || minute > 59 {
			return time.Time{}, "", false
		}
		target := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, rateLimitZone)
		if !target.After(now) {
			target = target.AddDate(0, 0, 1)
		}
		return target, "message-time", true
	}
	return time.Time{}, "", false
}
