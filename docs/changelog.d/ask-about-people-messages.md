### New features

- Find saved people by the messages they sent. Questions about a topic, such as "Who loves natural wine?", or an email domain now also search email and chat messages with `POST /api/v1/people/ask`. Each person who wrote about it is listed once, with the number of matching messages and the newest one's date, subject, and ID. Place, organization, and category filters still apply, and if message search fails you still get the profile matches. See [How messages match](/docs/usage/people/#how-messages-match).
