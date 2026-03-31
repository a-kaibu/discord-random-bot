package main

import (
	cryptorand "crypto/rand"
	"encoding/binary"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/bwmarrin/discordgo"
)

const version = "1.6.0"

func cryptoSeed() int64 {
	var b [8]byte
	cryptorand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]))
}

func main() {
	token := os.Getenv("DISCORD_TOKEN")
	if token == "" {
		log.Fatal("DISCORD_TOKEN is not set")
	}

	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		log.Fatal("Error creating Discord session: ", err)
	}

	dg.Identify.Intents = discordgo.IntentsGuildMessages |
		discordgo.IntentsMessageContent |
		discordgo.IntentGuildMembers
	dg.AddHandler(onReady)
	dg.AddHandler(onInteraction)
	dg.AddHandler(onMessage)

	if err := dg.Open(); err != nil {
		log.Fatal("Error opening connection: ", err)
	}
	defer dg.Close()

	registerCommands(dg)

	log.Println("Bot is running. Press Ctrl+C to exit.")
	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM)
	<-sc

	log.Println("Shutting down...")
}

func onReady(s *discordgo.Session, r *discordgo.Ready) {
	log.Printf("Logged in as %s#%s", r.User.Username, r.User.Discriminator)
}

// --- Slash command: /random ---
var (
	userMentionRe = regexp.MustCompile(`<@!?(\d+)>`)
	roleMentionRe = regexp.MustCompile(`<@&(\d+)>`)
	countRe       = regexp.MustCompile(`/(\d+)`)
)

func registerCommands(s *discordgo.Session) {
	cmd := &discordgo.ApplicationCommand{
		Name:        "random",
		Description: "🍡 メンションしたユーザーからランダムに抽選します",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "mentions",
				Description: "@user @role @everyone /count",
				Required:    true,
			},
		},
	}

	_, err := s.ApplicationCommandCreate(s.State.User.ID, "", cmd)
	if err != nil {
		log.Printf("Error registering /random: %v", err)
	} else {
		log.Println("Registered command: /random")
	}
}

// fetchAllMembers retrieves all non-bot members in a guild.
func fetchAllMembers(s *discordgo.Session, guildID string) ([]*discordgo.Member, error) {
	var all []*discordgo.Member
	after := ""
	for {
		members, err := s.GuildMembers(guildID, after, 1000)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			if m.User != nil && !m.User.Bot {
				all = append(all, m)
			}
		}
		if len(members) < 1000 {
			break
		}
		after = members[len(members)-1].User.ID
	}
	return all, nil
}

// membersWithRole returns member user IDs that have the given role.
func membersWithRole(members []*discordgo.Member, roleID string) []string {
	var ids []string
	for _, m := range members {
		for _, r := range m.Roles {
			if r == roleID {
				ids = append(ids, m.User.ID)
				break
			}
		}
	}
	return ids
}

func parseTargets(s *discordgo.Session, guildID, botID, input string) (candidates []string, count int, memberCache []*discordgo.Member, err error) {
	count = 1
	seen := map[string]bool{}

	add := func(uid string) {
		if uid == botID || seen[uid] {
			return
		}
		seen[uid] = true
		candidates = append(candidates, uid)
	}

	needMembers := strings.Contains(input, "@everyone") || roleMentionRe.MatchString(input)
	if needMembers {
		memberCache, err = fetchAllMembers(s, guildID)
		if err != nil {
			return nil, 0, nil, fmt.Errorf("メンバー取得に失敗: %w", err)
		}
	}

	// @everyone
	if strings.Contains(input, "@everyone") {
		for _, m := range memberCache {
			add(m.User.ID)
		}
	}

	// Role mentions <@&ID>
	for _, m := range roleMentionRe.FindAllStringSubmatch(input, -1) {
		roleID := m[1]
		for _, uid := range membersWithRole(memberCache, roleID) {
			add(uid)
		}
	}

	// User mentions <@ID>
	for _, m := range userMentionRe.FindAllStringSubmatch(input, -1) {
		add(m[1])
	}

	// /N count
	if m := countRe.FindStringSubmatch(input); len(m) > 1 {
		if n, e := strconv.Atoi(m[1]); e == nil && n > 0 {
			count = n
		}
	}

	return
}

// resolveNames bulk-fetches display names for all candidates.
// Uses the member list already fetched for @everyone/@role, falls back to GuildMember API.
func resolveNames(s *discordgo.Session, guildID string, candidates []string, memberCache []*discordgo.Member) []string {
	// Build lookup from cache
	cacheMap := make(map[string]*discordgo.Member, len(memberCache))
	for _, m := range memberCache {
		if m.User != nil {
			cacheMap[m.User.ID] = m
		}
	}

	names := make([]string, len(candidates))
	for i, id := range candidates {
		if m, ok := cacheMap[id]; ok {
			if m.Nick != "" {
				names[i] = m.Nick
			} else {
				names[i] = m.User.Username
			}
			continue
		}
		// Fallback: individual API call
		m, err := s.GuildMember(guildID, id)
		if err == nil && m.Nick != "" {
			names[i] = m.Nick
		} else if err == nil && m.User != nil {
			names[i] = m.User.Username
		} else {
			names[i] = id
		}
	}
	return names
}

func lottery(names []string, candidates []string, count int) string {
	if len(candidates) == 0 {
		return "⚠️ 抽選対象のユーザーがいないよ"
	}
	if count > len(candidates) {
		return fmt.Sprintf("⚠️ 当選人数 (%d) が候補者数 (%d) を超えてるよ", count, len(candidates))
	}

	r := rand.New(rand.NewSource(cryptoSeed()))
	r.Shuffle(len(candidates), func(a, b int) {
		candidates[a], candidates[b] = candidates[b], candidates[a]
	})
	winners := candidates[:count]

	var sb strings.Builder
	sb.WriteString("🍡 **抽選結果** 🍡\n")
	sb.WriteString(fmt.Sprintf("%d 人から %d 人を選びました！\n\n", len(names), count))
	for i, id := range winners {
		sb.WriteString(fmt.Sprintf("%d. <@%s>\n", i+1, id))
	}
	sb.WriteString("\n```\n")
	sb.WriteString(fmt.Sprintf("候補者 (%d人):\n", len(names)))
	for _, name := range names {
		sb.WriteString(fmt.Sprintf("  %s\n", name))
	}
	sb.WriteString("```")
	return sb.String()
}

func onInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionApplicationCommand {
		return
	}
	if i.ApplicationCommandData().Name == "random" {
		handleRandom(s, i)
	}
}

func handleRandom(s *discordgo.Session, i *discordgo.InteractionCreate) {
	// Defer immediately to avoid 3s timeout
	s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})

	data := i.ApplicationCommandData()
	var input string
	for _, opt := range data.Options {
		if opt.Name == "mentions" {
			input = opt.StringValue()
		}
	}

	candidates, count, memberCache, err := parseTargets(s, i.GuildID, s.State.User.ID, input)
	if err != nil {
		followup(s, i, "⚠️ "+err.Error())
		return
	}

	names := resolveNames(s, i.GuildID, candidates, memberCache)
	followup(s, i, lottery(names, candidates, count))
}

func followup(s *discordgo.Session, i *discordgo.InteractionCreate, content string) {
	_, err := s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
		Content: content,
	})
	if err != nil {
		log.Printf("Error sending followup: %v", err)
	}
}

// --- Mention handler ---
func infoMessage() string {
	return "🍡 **使い方** " + fmt.Sprintf("v%s", version) + "\n" +
		"`/random @A @B @C` → 1人抽選\n" +
		"`/random @A @B @C /2` → 2人抽選\n" +
		"`/random @everyone` → 全員から抽選\n" +
		"`/random @ロール /3` → ロールから3人抽選\n"
}

func onMessage(s *discordgo.Session, m *discordgo.MessageCreate) {
	if m.Author.ID == s.State.User.ID {
		return
	}

	botMentioned := false
	for _, u := range m.Mentions {
		if u.ID == s.State.User.ID {
			botMentioned = true
			break
		}
	}
	if !botMentioned {
		return
	}

	s.ChannelMessageSend(m.ChannelID, infoMessage())
}
