# SimpleFIN bridge

Connects banks in the US and Canada through [SimpleFIN Bridge](https://beta-bridge.simplefin.org/).
Every user needs an account of their own there, with their banks added to it.

To connect, the user creates a setup token at SimpleFIN and pastes it into Econumo. The bridge
exchanges it, which works only once, and the access it gets is kept encrypted in the user's browser.
Nothing is stored here.

[compose.example.yml](compose.example.yml) runs it locked down, without a published port.

| Setting | |
|---|---|
| `BRIDGE_SECRET`, `BRIDGE_KEY` | Two different texts of at least 32 characters |
| `SIMPLEFIN_SEARCH` | `true` lets users find their bank by name in Econumo. Off by default |

**About `SIMPLEFIN_SEARCH`.** SimpleFIN has no API for its list of banks, so the bridge reads its public
search page, at most once a second, and keeps an answer for a day. The page may change without notice:
the search then finds nothing and the bridge logs `bank search failed`. Without the setting users find
the 50 popular banks the bridge knows by itself, and a link to that page for the others. Ask SimpleFIN before you turn it on for many users.

**Limits of SimpleFIN**

- About 24 requests a day for each user. A sync is one request, or two if it covers more than 45 days.
  It turns the access off for users who go far beyond that.
- At most 90 days of history.

**Trying it out.** SimpleFIN's [developer guide](https://beta-bridge.simplefin.org/info/developers) shows a
demo token, a new one each time you load the page. The transactions behind it are made up from the
requested start date, so with it the checker fails rule A3, and syncs of different periods bring
different ones.
