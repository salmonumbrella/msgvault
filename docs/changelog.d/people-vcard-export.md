### New features

- Save one person, selected people, or everyone to a vCard 4.0 contact file with **Download contact card** in People, **Download all people (.vcf)** in **Settings → People**, or `msgvault person export`. Details msgvault guessed and sensitive fields such as Notes stay out of the file, and msgvault reports how many it left out. API clients can use owner-only `GET /api/v1/people/vcards`.
