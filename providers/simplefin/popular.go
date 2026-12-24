package simplefin

// popular are banks that SimpleFIN's search page had in December 2026, so that
// users see them without a search. Look a bank up there before you add it.
var popular = []string{
	"Alliant Credit Union", "Ally Bank", "American Express", "Apple Card (updated monthly)", "Bank of America",
	"Barclays", "BECU", "Betterment", "BMO (Canada)", "BMO (US)",
	"Capital One", "Charles Schwab", "Chase", "Chime", "CIBC",
	"Citibank", "Citizens Bank", "Desjardins", "Discover", "E*TRADE",
	"EQ Bank", "Fidelity Investments", "Fifth Third Bank", "First Citizens Bank", "HSBC",
	"Huntington Bank", "KeyBank", "M&T Bank", "Marcus by Goldman Sachs", "National Bank of Canada",
	"Navy Federal Credit Union", "PenFed Credit Union", "PNC Bank", "RBC Royal Bank of Canada", "Regions Bank",
	"Robinhood", "Santander Bank", "Scotiabank", "Simplii Financial", "SoFi",
	"Synchrony Bank", "Tangerine", "TD Bank (US)", "TD Canada Trust", "Truist",
	"U.S. Bank", "USAA", "Vanguard", "Wealthfront", "Wells Fargo",
}

// known has the names people know for what the page calls otherwise. A bank in
// popular must have the same name when it is found.
var known = map[string]string{
	"Chase Bank":                           "Chase",
	"Discover Credit Card":                 "Discover",
	"Charles Schwab US":                    "Charles Schwab",
	"Marcus BY GOLDMAN SACHS":              "Marcus by Goldman Sachs",
	"Barclays US":                          "Barclays",
	"Apple Card (Updated Monthly)":         "Apple Card (updated monthly)",
	"First Citizens Bank (Raleigh, NC)":    "First Citizens Bank",
	"Key Bank":                             "KeyBank",
	"HSBC (US)":                            "HSBC",
	"PENFED":                               "PenFed Credit Union",
	"E*Trade":                              "E*TRADE",
	"Betterment (Login with App Password)": "Betterment",
	"Royal Bank of Canada":                 "RBC Royal Bank of Canada",
	"National Bank Of Canada":              "National Bank of Canada",
	"Desjardins Group":                     "Desjardins",
	"Tangerine Bank (CA)":                  "Tangerine",
}
