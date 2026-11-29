// Shared display formatting so every table renders timestamps the same way.
export function deletionGuardText(value: { delete_planned?: number; delete_limit?: number }): string {
	return `自动同步删除已中止：计划删除 ${value.delete_planned ?? 0} 个文件，超过上限 ${value.delete_limit ?? 0}；本次同步删除 0 个文件`;
}

// Storage entries arrive as RFC3339 with nanosecond precision, history events
// as RFC3339 in UTC; both must read as plain local wall-clock time.
export function formatTimestamp(timestamp: string): string {
	if (!timestamp) return "";
	const date = new Date(timestamp);
	if (Number.isNaN(date.getTime())) return timestamp;
	const parts = new Intl.DateTimeFormat("zh-CN", {
		year: "numeric",
		month: "2-digit",
		day: "2-digit",
		hour: "2-digit",
		minute: "2-digit",
		second: "2-digit",
		hour12: false,
	}).formatToParts(date);
	const value = (type: Intl.DateTimeFormatPartTypes) =>
		parts.find((part) => part.type === type)?.value ?? "";
	return `${value("year")}-${value("month")}-${value("day")} ${value("hour")}:${value("minute")}:${value("second")}`;
}
