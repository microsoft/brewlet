namespace Brewlet.Tool.Tests;

public sealed class LaunchDescriptorTests : IDisposable
{
    private readonly string output = Directory.CreateTempSubdirectory("brewlet-launch-").FullName;

    [Fact]
    public void Default_descriptor_leaves_the_command_to_the_runtime_entrypoint()
    {
        var path = LaunchDescriptor.Write("App.dll", ProcessOptions.Default, output);

        Assert.Equal(
            """
            {
              "schemaVersion": 1,
              "process": {
                "command": [],
                "args": [
                  "/app/App.dll"
                ],
                "workingDir": "/app"
              }
            }

            """.ReplaceLineEndings("\n"),
            File.ReadAllText(path).ReplaceLineEndings("\n"));
    }

    [Fact]
    public void Writes_command_arguments_working_directory_and_ordered_environment()
    {
        var options = new ProcessOptions(
            ["/usr/bin/dotnet"],
            ["--urls", "http://+:8080"],
            "/app/data",
            LaunchDescriptor.ParseEnvironment(["ZETA=1", "ASPNETCORE_ENVIRONMENT=Production", "EMPTY="]));

        var json = File.ReadAllText(LaunchDescriptor.Write("Web.dll", options, output));

        Assert.Contains("\"command\": [\n      \"/usr/bin/dotnet\"\n    ]", json.ReplaceLineEndings("\n"), StringComparison.Ordinal);
        Assert.Contains("\"/app/Web.dll\",\n      \"--urls\",\n      \"http://+:8080\"", json.ReplaceLineEndings("\n"), StringComparison.Ordinal);
        Assert.Contains("\"workingDir\": \"/app/data\"", json, StringComparison.Ordinal);
        Assert.True(json.IndexOf("ZETA", StringComparison.Ordinal) < json.IndexOf("ASPNETCORE", StringComparison.Ordinal));
        Assert.Contains("\"name\": \"EMPTY\",\n        \"value\": \"\"", json.ReplaceLineEndings("\n"), StringComparison.Ordinal);
    }

    [Theory]
    [InlineData("app", null, "workingDir must be absolute")]
    [InlineData("/app", "PATH=/bin", "PATH belongs to the runtime image")]
    [InlineData("/app", "A=1;A=2", "duplicate environment name 'A'")]
    public void Refuses_what_the_launch_contract_refuses(string workingDirectory, string? environment, string expected)
    {
        var options = ProcessOptions.Default with
        {
            WorkingDirectory = workingDirectory,
            Environment = LaunchDescriptor.ParseEnvironment(environment?.Split(';') ?? []),
        };

        var refused = Assert.Throws<ProducerException>(() => LaunchDescriptor.Write("App.dll", options, output));

        Assert.StartsWith("InvalidLaunchConfig:", refused.Message, StringComparison.Ordinal);
        Assert.Contains(expected, refused.Message, StringComparison.Ordinal);
    }

    [Theory]
    [InlineData("NOVALUE")]
    [InlineData("=value")]
    public void Environment_entries_need_a_name_and_an_equals_sign(string entry)
    {
        var refused = Assert.Throws<ProducerException>(() => LaunchDescriptor.ParseEnvironment([entry]));

        Assert.Contains("NAME=VALUE", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void A_hand_written_descriptor_must_be_a_regular_json_object()
    {
        var good = Path.Combine(output, "launch.json");
        File.WriteAllText(good, """{"schemaVersion": 1, "process": {"args": ["/app/App.dll"]}}""");
        var array = Path.Combine(output, "array.json");
        File.WriteAllText(array, "[]");
        var broken = Path.Combine(output, "broken.json");
        File.WriteAllText(broken, "{");

        Assert.Equal(good, LaunchDescriptor.Existing(good));
        Assert.Contains("not a JSON object", Assert.Throws<ProducerException>(() => LaunchDescriptor.Existing(array)).Message, StringComparison.Ordinal);
        Assert.StartsWith("InvalidLaunchConfig:", Assert.Throws<ProducerException>(() => LaunchDescriptor.Existing(broken)).Message, StringComparison.Ordinal);
        Assert.Contains("regular, non-symlink", Assert.Throws<ProducerException>(() => LaunchDescriptor.Existing(Path.Combine(output, "none.json"))).Message, StringComparison.Ordinal);
    }

    public void Dispose() => Directory.Delete(output, recursive: true);
}
