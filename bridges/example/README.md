# Example bridge

A bridge to a bank that does not exist. Use it to try out Econumo's side and to see each kind of
question. Do not type real bank data into it.

| Service | Shows | Answers |
|---|---|---|
| `fake-sms` | a password, then a code that can be sent again | `demo`, `pä ss"wörd`, `004217` |
| `fake-approval` | a message, then waiting for an approval | OK |
| `fake-captcha` | a picture, then a choice | `7K2M`, Personal |
| `fake-oauth` | the bank's own page. It does not exist: paste the return address yourself | `code=demo` and the `state` of the link |
| `fake-hub` | an intermediary with a list of 5,000 banks | `demo-token` |
| `fake-search` | an intermediary whose banks are searched | `demo-token` |
| `fake-trouble` | a slow first sync (40 seconds), partial errors, a token replaced at every sync, a code at every third sync | as `fake-sms` |

[compose.example.yml](compose.example.yml) runs it locked down, without a published port.
