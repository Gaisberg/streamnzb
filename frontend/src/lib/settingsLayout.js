// SETTING_ROW_GRID is the one settings-row shape: the label and its
// description share the left column; the control sits in a fixed-width right
// column, centred on them, so every control on a page starts and ends at the
// same x. Rows that build their own FormItem use it too.
export const SETTING_ROW_GRID = "flex flex-col gap-2 sm:grid sm:grid-cols-[minmax(0,1fr)_minmax(0,18rem)] sm:items-center sm:gap-x-8"
