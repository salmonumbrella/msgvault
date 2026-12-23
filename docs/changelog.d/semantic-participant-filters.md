### Bug fixes

- Semantic and hybrid search over HTTP now return only that sender's messages when you filter by `sender_name`; HTTP keyword search rejects the filter instead of ignoring it. In semantic, hybrid, and HTTP keyword search, `to:`, `cc:`, `bcc:`, and their `-` forms now match phone numbers as stored, as in `renewal -to:+12025550101`. In semantic and hybrid search, a complete email address in these filters now matches exactly.
