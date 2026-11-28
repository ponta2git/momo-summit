package discord

import (
	"errors"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// Mentions controls who may be pinged in a Discord message.
// Its zero value forbids all mentions.
type Mentions struct {
	users []string
}

// MentionNone returns a Mentions value that pings nobody.
func MentionNone() Mentions {
	return Mentions{}
}

// MentionUsers returns a Mentions value targeting specific user IDs.
// All IDs are validated against the configured fixed 4-member roster before sending.
func MentionUsers(userIDs ...string) Mentions {
	copied := make([]string, len(userIDs))
	copy(copied, userIDs)
	return Mentions{users: copied}
}

func denyAllAllowedMentions() disgodiscord.AllowedMentions {
	return disgodiscord.AllowedMentions{
		Parse:       []disgodiscord.AllowedMentionType{},
		Roles:       []snowflake.ID{},
		Users:       []snowflake.ID{},
		RepliedUser: false,
	}
}

func buildAllowedMentions(m Mentions, rosterAllowlist map[string]struct{}) (disgodiscord.AllowedMentions, error) {
	am := denyAllAllowedMentions()
	if len(m.users) == 0 {
		return am, nil
	}

	users := make([]snowflake.ID, 0, len(m.users))
	seen := make(map[string]struct{}, len(m.users))
	for _, raw := range m.users {
		if _, ok := rosterAllowlist[raw]; !ok {
			return disgodiscord.AllowedMentions{}, errors.New("mention target outside configured member roster")
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		id, err := snowflake.Parse(raw)
		if err != nil {
			return disgodiscord.AllowedMentions{}, errors.New("invalid mention snowflake")
		}
		users = append(users, id)
	}
	am.Users = users
	return am, nil
}
