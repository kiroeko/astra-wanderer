using System.Runtime.CompilerServices;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace Astra.Network;

[JsonConverter(typeof(JsonStringEnumConverter<BackendRoomSeatState>))]
public enum BackendRoomSeatState { Connected, Reconnecting }

public sealed record BackendRoomSeat(string CharacterId, uint ActorId, BackendRoomSeatState State, bool Hidden = false);

public abstract record BackendRoomMembershipUpdate
{
    public sealed record Snapshot(string RoomId,
        [property: JsonNumberHandling(JsonNumberHandling.AllowReadingFromString)] ulong Epoch, BackendRoomSeat Self,
        BackendRoomSeat[] Members) : BackendRoomMembershipUpdate;

    public sealed record Changes(BackendRoomSeat? Self, BackendRoomSeat[] Joins, BackendRoomSeat[] Updates,
        BackendRoomSeat[] Leaves) : BackendRoomMembershipUpdate;

    public sealed record Revoked(string Reason) : BackendRoomMembershipUpdate;
}

public sealed class BackendRoomMembershipRoster
{
    private readonly Dictionary<uint, BackendRoomSeat> _members = [];

    public string? RoomId { get; private set; }
    public ulong Epoch { get; private set; }
    public BackendRoomSeat? Self { get; private set; }
    public IReadOnlyCollection<BackendRoomSeat> Members => _members.Values;

    /// <summary>Discard the local roster after a stream ends or fails.</summary>
    public void Clear()
    {
        RoomId = null;
        Epoch = 0;
        Self = null;
        _members.Clear();
    }

    public void Apply(BackendRoomMembershipUpdate update)
    {
        switch (update)
        {
            case BackendRoomMembershipUpdate.Snapshot snapshot:
                Clear();
                RoomId = snapshot.RoomId;
                Epoch = snapshot.Epoch;
                Self = snapshot.Self;
                foreach (var member in snapshot.Members)
                    _members[member.ActorId] = member;
                break;
            case BackendRoomMembershipUpdate.Changes change when Self is not null:
                Self = change.Self ?? Self;
                foreach (var member in change.Leaves)
                    _members.Remove(member.ActorId);
                foreach (var member in change.Joins)
                    _members[member.ActorId] = member;
                foreach (var member in change.Updates)
                    _members[member.ActorId] = member;
                break;
            case BackendRoomMembershipUpdate.Revoked:
                Clear();
                break;
        }
    }
}

public sealed partial class BackendClient
{
    /// <summary>Watch authoritative seats in the specified room using your own admitted character.</summary>
    /// <remarks>
    /// Each stream starts with a snapshot. The same seat stays present during the gameplay reconnect window.
    /// If the HTTP stream ends or fails, clear the cached roster and open a new stream to get current membership.
    /// </remarks>
    public async IAsyncEnumerable<BackendRoomMembershipUpdate> RoomMembershipAsync(string room, string character,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        var path = $"v1/rooms/{Uri.EscapeDataString(room)}/members/live?character_id={Uri.EscapeDataString(character)}";
        using var response = await OpenEventStreamAsync(path, stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        string? kind = null;
        string? data = null;
        while (await reader.ReadLineAsync(stop) is { } line)
        {
            if (line.StartsWith("event: ", StringComparison.Ordinal))
                kind = line[7..];
            else if (line.StartsWith("data: ", StringComparison.Ordinal))
                data = line[6..];
            else if (line.Length == 0)
            {
                switch (kind)
                {
                    case "snapshot":
                        var snapshot = ReadRoomMembership<BackendRoomMembershipUpdate.Snapshot>(data);
                        if (snapshot.Self is null || snapshot.Self.CharacterId != character || snapshot.RoomId != room ||
                            snapshot.Epoch == 0 || snapshot.Members is null)
                            throw new InvalidDataException("Invalid authoritative room membership snapshot.");
                        yield return snapshot;
                        break;
                    case "members":
                        var changes = ReadRoomMembership<BackendRoomMembershipUpdate.Changes>(data);
                        if (changes.Joins is null || changes.Updates is null || changes.Leaves is null)
                            throw new InvalidDataException("Invalid authoritative room membership change.");
                        yield return changes;
                        break;
                    case "revoked":
                        yield return ReadRoomMembership<BackendRoomMembershipUpdate.Revoked>(data);
                        yield break;
                }
                kind = null;
                data = null;
            }
        }
    }

    private static T ReadRoomMembership<T>(string? data) where T : BackendRoomMembershipUpdate =>
        data is not null && JsonSerializer.Deserialize<T>(data, JsonOptions) is { } update ? update :
            throw new InvalidDataException("The authoritative room membership event is missing its payload.");
}
