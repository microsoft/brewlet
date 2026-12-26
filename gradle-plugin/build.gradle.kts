plugins {
    `java-gradle-plugin`
}

group = "sh.brewlet"
version = "0.14.6"

repositories { mavenCentral() }

dependencies {
    testImplementation("org.junit.jupiter:junit-jupiter:6.1.3")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

tasks.withType<JavaCompile>().configureEach { options.release = 17 }

tasks.test { useJUnitPlatform() }

gradlePlugin {
    plugins {
        create("brewlet") {
            id = "sh.brewlet"
            implementationClass = "sh.brewlet.gradle.BrewletPlugin"
        }
    }
}