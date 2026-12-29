package report

import "testing"

func TestRemovalStatementCoversEveryTarget(t *testing.T) {
	for _, target := range []string{
		TargetEvent, TargetLiveRoom, TargetMediaAsset, TargetComment,
		TargetChatMessage, TargetUser, TargetForumPost,
	} {
		query, action := removalStatement(target)
		if query == "" || action == "" {
			t.Fatalf("target %q has no removal statement/action", target)
		}
		if ownerQuery(target) == "" {
			t.Fatalf("target %q has no owner query", target)
		}
	}
	if query, _ := removalStatement("nonsense"); query != "" {
		t.Fatal("unknown target must not produce a removal statement")
	}
}
