namespace Brewlet.Tool.Tests;

public sealed class CommandTests
{
    [Fact]
    public void Build_stages_the_publish_output_runs_the_cli_and_cleans_up()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "the fake CLI is a shell script");
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet();
        var store = Path.Combine(layout.Root, "oci");

        var (status, _, error) = Run(
            "build", "registry.example.com/apps/api:v1", "--publish-dir", layout.Directory,
            "--platform", "linux/amd64", "--platform", "linux/arm64", "--store", store,
            "--env", "DOTNET_gcServer=0", "--executable", cli.Executable);

        Assert.Equal(0, status);
        Assert.Equal("", error);
        var arguments = cli.Arguments;
        Assert.Equal(["build", "registry.example.com/apps/api:v1", "--store", store, "--platform", "linux/amd64", "--platform", "linux/arm64", "--launch"], arguments[..9]);
        Assert.EndsWith("dependencies:/app", arguments[11], StringComparison.Ordinal);
        Assert.EndsWith("application:/app", arguments[13], StringComparison.Ordinal);
        Assert.Equal(
            [
                "./Newtonsoft.Json.dll", "./de/Newtonsoft.Json.resources.dll", "./runtimes/linux-x64/native/libsample.so",
                "./App.deps.json", "./App.dll", "./App.runtimeconfig.json", "./Greeting.dll", "./appsettings.json",
            ],
            cli.StagedFiles);
        Assert.All([arguments[11], arguments[13]], layer => Assert.False(Path.IsPathRooted(layer), layer));
        Assert.Contains("\"/app/App.dll\"", cli.Launch, StringComparison.Ordinal);
        Assert.Contains("DOTNET_gcServer", cli.Launch, StringComparison.Ordinal);
        Assert.False(Directory.Exists(Path.GetDirectoryName(arguments[9])), "the staging directory is removed");
    }

    [Fact]
    public void A_cli_failure_passes_its_exit_status_through()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "the fake CLI is a shell script");
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet(exitCode: 3);

        var (status, _, _) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--executable", cli.Executable);

        Assert.Equal(3, status);
    }

    [Fact]
    public void A_hand_written_launch_is_passed_unchanged()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "the fake CLI is a shell script");
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet();
        var launch = Path.Combine(layout.Root, "launch.json");
        File.WriteAllText(launch, """{"schemaVersion": 1, "process": {"command": ["/usr/bin/dotnet"], "args": ["/app/App.dll"]}}""");

        var (status, _, _) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--launch", launch, "--executable", cli.Executable);

        Assert.Equal(0, status);
        Assert.Equal(launch, cli.Arguments[5]);
    }

    [Fact]
    public void A_hand_written_launch_cannot_be_mixed_with_process_options()
    {
        using var layout = new PublishLayout().ConsoleApp();
        var launch = Path.Combine(layout.Root, "launch.json");
        File.WriteAllText(launch, "{}");

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--launch", launch, "--arg=--verbose");

        Assert.Equal(1, status);
        Assert.Contains("--launch is authoritative", error, StringComparison.Ordinal);
    }

    [Fact]
    public void Refusals_exit_1_before_the_cli_runs()
    {
        using var layout = new PublishLayout().SelfContainedRuntimeConfig("App").File("App.dll");
        using var cli = new FakeBrewlet();

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--executable", cli.Executable);

        Assert.Equal(1, status);
        Assert.StartsWith("dotnet-brewlet: App is published self-contained", error, StringComparison.Ordinal);
        Assert.False(cli.Ran);
    }

    [Theory]
    [InlineData("--store", "oci")]
    [InlineData("--result", "result.json")]
    public void Outputs_inside_the_publish_directory_are_refused(string option, string name)
    {
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet();
        var inside = Path.Combine(layout.Directory, name);

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            option, inside, "--executable", cli.Executable);

        Assert.Equal(1, status);
        Assert.Contains("is inside the publish directory", error, StringComparison.Ordinal);
        Assert.False(cli.Ran);
        Assert.False(Path.Exists(inside));
    }

    [Fact]
    public void An_output_inside_the_publish_directory_is_refused_through_a_link()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "symbolic links need privileges on Windows");
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet();
        var link = Path.Combine(layout.Root, "published-link");
        Directory.CreateSymbolicLink(link, layout.Directory);
        var inside = Path.Combine(layout.Directory, "oci");

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", link, "--platform", "linux/amd64",
            "--store", inside, "--executable", cli.Executable);

        Assert.Equal(1, status);
        Assert.Contains("is inside the publish directory", error, StringComparison.Ordinal);
        Assert.False(cli.Ran);
    }

    [Fact]
    public void An_unreadable_file_is_reported_not_thrown()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "Unix modes");
        Assert.SkipWhen(Environment.UserName == "root", "root reads any file");
        using var layout = new PublishLayout().ConsoleApp();
        using var cli = new FakeBrewlet();
        File.SetUnixFileMode(Path.Combine(layout.Directory, "App.runtimeconfig.json"), UnixFileMode.None);

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--executable", cli.Executable);

        Assert.Equal(1, status);
        Assert.StartsWith("dotnet-brewlet: ", error, StringComparison.Ordinal);
        Assert.False(cli.Ran);
    }

    [Fact]
    public void A_missing_cli_is_named_with_the_way_to_fix_it()
    {
        using var layout = new PublishLayout().ConsoleApp();

        var (status, _, error) = Run(
            "build", "api:v1", "--publish-dir", layout.Directory, "--platform", "linux/amd64",
            "--executable", Path.Combine(layout.Root, "no-such-brewlet"));

        Assert.Equal(1, status);
        Assert.Contains("--executable", error, StringComparison.Ordinal);
    }

    [Theory]
    [InlineData("build", "api:v1", "--publish-dir", "out")]
    [InlineData("build", "api:v1", "--platform", "linux/amd64")]
    [InlineData("push")]
    [InlineData("deploy")]
    public void Usage_errors_exit_2(params string[] arguments)
    {
        var (status, _, error) = Run(arguments);

        Assert.Equal(2, status);
        Assert.Contains("dotnet brewlet --help", error, StringComparison.Ordinal);
    }

    [Fact]
    public void Help_exits_0()
    {
        var (status, output, _) = Run("build", "--help");

        Assert.Equal(0, status);
        Assert.Contains("--publish-dir", output, StringComparison.Ordinal);
    }

    [Fact]
    public void Push_refuses_before_a_build_and_uploads_after_one()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "the fake CLI is a shell script");
        using var cli = new FakeBrewlet();
        var store = Path.Combine(cli.Root, "oci");

        var (refused, _, error) = Run("push", "api:v1", "--store", store, "--executable", cli.Executable);
        Assert.Equal(1, refused);
        Assert.Contains("run 'dotnet brewlet build api:v1' first", error, StringComparison.Ordinal);
        Assert.False(cli.Ran);

        Directory.CreateDirectory(store);
        File.WriteAllText(Path.Combine(store, "index.json"), "{}");
        var (status, _, _) = Run("push", "api:v1", "--store", store, "--push-result", "push.json", "--executable", cli.Executable);

        Assert.Equal(0, status);
        Assert.Equal(["push", "api:v1", "--store", store, "--source", "api:v1", "--push-result", "push.json"], cli.Arguments);
    }

    [Fact]
    public void Verbose_prints_the_cli_command_quoted()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "the fake CLI is a shell script");
        using var cli = new FakeBrewlet();
        var store = Path.Combine(cli.Root, "oci");
        Directory.CreateDirectory(store);
        File.WriteAllText(Path.Combine(store, "index.json"), "{}");

        var (_, _, log) = Run("push", "api:v1", "--store", store, "--push-result", "a b.json", "--executable", cli.Executable, "--verbose");

        Assert.Contains($"Executing: {cli.Executable} push api:v1 --store {store} --source api:v1 --push-result 'a b.json'", log, StringComparison.Ordinal);
    }

    private static (int Status, string Output, string Error) Run(params string[] arguments)
    {
        using var output = new StringWriter();
        using var error = new StringWriter();
        var status = Program.Run(arguments, output, error);
        return (status, output.ToString(), error.ToString());
    }
}
